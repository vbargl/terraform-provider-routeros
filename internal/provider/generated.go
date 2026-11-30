package provider

//go:generate go run ../generator generate -schema ../../schema/routeros-7.25.2.json -resources ../../schema/resources.json -out generated_menus.go -docs ../../docs/resources

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type fieldKind int

const (
	textField fieldKind = iota
	boolField
	durationField
)

type generatedField struct {
	attr, field, description string
	kind                     fieldKind
}

// pattern is the behavior a generated resource shares with other menus.
type pattern int

const (
	// listPattern manages one object by ID.
	listPattern pattern = iota
	// orderedListPattern is a list whose position is managed with place_before.
	orderedListPattern
	// settingsPattern manages the single settings object of a menu.
	settingsPattern
)

// generatedMenu describes a resource derived from the RouterOS command tree.
type generatedMenu struct {
	name, menu string
	pattern    pattern
	dynamic    bool
	fields     []generatedField
}

func (m generatedMenu) ordered() bool   { return m.pattern == orderedListPattern }
func (m generatedMenu) singleton() bool { return m.pattern == settingsPattern }

type generatedObject struct {
	generatedMenu
	client   commandRunner
	menuLock *sync.Mutex
}

func (f generatedField) normalize(value string) string {
	switch f.kind {
	case boolField:
		switch value {
		case "true", "yes":
			return "yes"
		case "false", "no":
			return "no"
		}
	case durationField:
		return normalizeDuration(value)
	}
	return value
}

func (r *generatedObject) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + r.name
}

func (r *generatedObject) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	attributes := map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, PlanModifiers: keep, Description: "RouterOS object ID."},
	}
	for _, f := range r.fields {
		attributes[f.attr] = schema.StringAttribute{
			Optional: true, Computed: true, PlanModifiers: keep,
			Description: strings.TrimSpace(f.description + " RouterOS property " + f.field + "."),
		}
	}
	if r.ordered() {
		attributes["place_before"] = schema.StringAttribute{Optional: true, Description: "ID of an object that must appear later in the same menu. Omit to leave position unmanaged."}
	}
	summary := "Manage objects in the RouterOS " + r.menu + " menu."
	if r.singleton() {
		summary = "Manage the settings of the RouterOS " + r.menu + " menu. Destroying the resource leaves the settings unchanged."
	}
	resp.Schema = schema.Schema{
		Attributes: attributes,
		Description: summary + " Generated from the RouterOS " + generatedSchemaVersion +
			" command tree. Omitted attributes are not managed.",
	}
}

func (r *generatedObject) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client, _ = req.ProviderData.(commandRunner)
	if client, ok := req.ProviderData.(*routerClient); ok && r.ordered() {
		lock, _ := orderedMenuLocks.LoadOrStore([2]string{client.address, r.menu}, &sync.Mutex{})
		r.menuLock = lock.(*sync.Mutex)
	}
}

func (r *generatedObject) lock() func() {
	if r.menuLock == nil {
		return func() {}
	}
	r.menuLock.Lock()
	return r.menuLock.Unlock
}

func (r *generatedObject) ready(diagnostics *diag.Diagnostics) bool {
	if r.client != nil {
		return true
	}
	diagnostics.AddError("Managed RouterOS access required", "Use a provider configuration with ephemeral_access disabled.")
	return false
}

// read returns the projected row, or nil if the object no longer exists. For
// ordered menus, place-before is set to anchor when the anchor appears later.
func (r *generatedObject) read(ctx context.Context, id, anchor string) (map[string]string, error) {
	words := []string{r.menu + "/print"}
	if r.singleton() {
		rows, _, err := r.client.run(ctx, words...)
		if err != nil {
			return nil, err
		}
		if len(rows) != 1 {
			return nil, errors.New("expected one RouterOS settings object")
		}
		return rows[0], nil
	}
	if !objectID.MatchString(id) {
		return nil, errors.New("expected a RouterOS object ID")
	}
	fields := []string{".id"}
	for _, f := range r.fields {
		fields = append(fields, f.field)
	}
	if r.dynamic {
		fields = append(fields, "dynamic")
	}
	words = append(words, "=.proplist="+strings.Join(fields, ","))
	if !r.ordered() {
		words = append(words, "?.id="+strings.ToUpper(id))
	}
	rows, _, err := r.client.run(ctx, words...)
	if err != nil {
		return nil, err
	}
	for index, row := range rows {
		if !strings.EqualFold(row[".id"], id) {
			continue
		}
		if row["dynamic"] == "true" || row["dynamic"] == "yes" {
			return nil, errors.New("dynamic RouterOS objects cannot be managed")
		}
		delete(row, "place-before")
		if anchor != "" {
			for _, later := range rows[index+1:] {
				if strings.EqualFold(later[".id"], anchor) {
					row["place-before"] = later[".id"]
					break
				}
			}
		}
		return row, nil
	}
	return nil, nil
}

// store writes the row to state. A property that RouterOS omits keeps its
// prior value, because RouterOS leaves out some properties at their default.
// Attributes in planned keep their planned value: a write can change
// unmanaged properties, and the next refresh records them.
func (r *generatedObject) store(ctx context.Context, state *tfsdk.State, prior objectAttributes, id string, row map[string]string, planned map[string]bool, diagnostics *diag.Diagnostics) {
	diagnostics.Append(state.SetAttribute(ctx, path.Root("id"), types.StringValue(id))...)
	for _, f := range r.fields {
		var before types.String
		diagnostics.Append(prior.GetAttribute(ctx, path.Root(f.attr), &before)...)
		known := !before.IsNull() && !before.IsUnknown()
		value, present := row[f.field]
		switch {
		case known && planned[f.attr]:
			value = before.ValueString()
		case !present && known:
			value = before.ValueString()
		case known && f.normalize(value) == f.normalize(before.ValueString()):
			value = before.ValueString()
		case f.kind == boolField:
			// The API reports true and false; configurations use yes and no.
			value = f.normalize(value)
		}
		diagnostics.Append(state.SetAttribute(ctx, path.Root(f.attr), types.StringValue(value))...)
	}
	if r.ordered() {
		anchor := types.StringNull()
		if row["place-before"] != "" {
			var before types.String
			diagnostics.Append(prior.GetAttribute(ctx, path.Root("place_before"), &before)...)
			anchor = before
		}
		diagnostics.Append(state.SetAttribute(ctx, path.Root("place_before"), anchor)...)
	}
}

func (r *generatedObject) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if !r.ready(&resp.Diagnostics) {
		return
	}
	var id, anchor types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	if r.ordered() {
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("place_before"), &anchor)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	defer r.lock()()
	row, err := r.read(ctx, id.ValueString(), anchor.ValueString())
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Read RouterOS object", err.Error())
	case row == nil:
		resp.State.RemoveResource(ctx)
	default:
		r.store(ctx, &resp.State, req.State, id.ValueString(), row, nil, &resp.Diagnostics)
	}
}

func (r *generatedObject) write(ctx context.Context, config tfsdk.Config, plan tfsdk.Plan, prior *tfsdk.State, state *tfsdk.State, id string, diagnostics *diag.Diagnostics) {
	if !r.ready(diagnostics) {
		return
	}
	var anchor types.String
	if r.ordered() {
		diagnostics.Append(plan.GetAttribute(ctx, path.Root("place_before"), &anchor)...)
		if anchor.IsUnknown() || (!anchor.IsNull() && (!objectID.MatchString(anchor.ValueString()) || strings.EqualFold(anchor.ValueString(), id))) {
			diagnostics.AddError("Invalid position anchor", "Supply the RouterOS object ID of another object in the same menu.")
		}
	}
	if diagnostics.HasError() {
		return
	}
	defer r.lock()()
	if r.singleton() {
		id = r.menu
	}
	command := "add"
	var current map[string]string
	if id != "" {
		var err error
		if current, err = r.read(ctx, id, anchor.ValueString()); err != nil {
			diagnostics.AddError("Check RouterOS object", err.Error())
			return
		}
		if current == nil {
			diagnostics.AddError("Update RouterOS object", "The object disappeared. Refresh the plan.")
			return
		}
		command = "set"
	}
	words := []string{r.menu + "/" + command}
	if command == "set" && !r.singleton() {
		words = append(words, "=.id="+id)
	}
	omitted := map[string]bool{}
	for _, f := range r.fields {
		// Only configured attributes are managed. The plan also carries
		// values of omitted attributes from state.
		var value types.String
		diagnostics.Append(config.GetAttribute(ctx, path.Root(f.attr), &value)...)
		switch {
		case value.IsNull():
			omitted[f.attr] = true
		case value.IsUnknown():
			diagnostics.AddError("Unknown RouterOS setting", fmt.Sprintf("The value of %s must be known before writing the object.", f.attr))
		case command == "add" && value.ValueString() == "":
			// Let RouterOS apply its default.
		case command == "set" && f.normalize(r.observed(ctx, prior, current, f)) == f.normalize(value.ValueString()):
		default:
			words = append(words, "="+f.field+"="+value.ValueString())
		}
	}
	if command == "add" && !anchor.IsNull() {
		words = append(words, "=place-before="+strings.ToUpper(anchor.ValueString()))
	}
	if diagnostics.HasError() {
		return
	}
	minimum := 2
	if r.singleton() {
		minimum = 1
	}
	if command == "add" || len(words) > minimum {
		_, created, err := r.client.run(ctx, words...)
		if err != nil {
			diagnostics.AddError("Write RouterOS object", err.Error())
			return
		}
		if command == "add" {
			if !objectID.MatchString(created) {
				diagnostics.AddError("Missing RouterOS object ID", "The command succeeded without returning a valid ID. Inspect the router and import the object before retrying.")
				return
			}
			id = created
		}
	}
	if r.ordered() && command == "set" && !anchor.IsNull() && current["place-before"] == "" {
		if _, _, err := r.client.run(ctx, r.menu+"/move", "=numbers="+id, "=destination="+strings.ToUpper(anchor.ValueString())); err != nil {
			diagnostics.AddError("Move RouterOS object", err.Error())
			return
		}
	}
	row, err := r.read(ctx, id, anchor.ValueString())
	if err != nil || row == nil {
		detail := fmt.Sprintf("Object %s could not be read after the write.", id)
		if err != nil {
			detail += " " + err.Error()
		}
		if command == "add" {
			// Keep the binding so that a refresh can recover the object.
			diagnostics.Append(state.SetAttribute(ctx, path.Root("id"), types.StringValue(id))...)
			diagnostics.AddError("RouterOS object was created but could not be verified", detail+" Its ID was retained. Refresh before applying again.")
		} else {
			diagnostics.AddError("Verify RouterOS object", detail)
		}
		return
	}
	r.store(ctx, state, plan, id, row, omitted, diagnostics)
}

// observed is the router value of a field. A property that RouterOS omits is
// at its default, which state recorded when it was last written.
func (r *generatedObject) observed(ctx context.Context, prior *tfsdk.State, row map[string]string, f generatedField) string {
	if value, present := row[f.field]; present || prior == nil {
		return value
	}
	var before types.String
	prior.GetAttribute(ctx, path.Root(f.attr), &before)
	return before.ValueString()
}

func (r *generatedObject) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	r.write(ctx, req.Config, req.Plan, nil, &resp.State, "", &resp.Diagnostics)
}

func (r *generatedObject) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var id types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	if !resp.Diagnostics.HasError() {
		r.write(ctx, req.Config, req.Plan, &req.State, &resp.State, id.ValueString(), &resp.Diagnostics)
	}
}

func (r *generatedObject) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.singleton() || !r.ready(&resp.Diagnostics) {
		return
	}
	var id types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	defer r.lock()()
	row, err := r.read(ctx, id.ValueString(), "")
	if err == nil && row != nil {
		_, _, err = r.client.run(ctx, r.menu+"/remove", "=.id="+row[".id"])
	}
	if err != nil {
		resp.Diagnostics.AddError("Delete RouterOS object", err.Error())
	}
}

func (r *generatedObject) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id := strings.ToUpper(req.ID)
	switch {
	case r.singleton() && req.ID == r.menu:
		id = r.menu
	case r.singleton():
		resp.Diagnostics.AddError("Invalid RouterOS settings ID", "Use the menu path "+r.menu+".")
		return
	case !objectID.MatchString(req.ID):
		resp.Diagnostics.AddError("Invalid RouterOS object ID", "Use the RouterOS API ID, for example *A.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), types.StringValue(id))...)
}

func (r *generatedObject) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	if !r.ordered() {
		return
	}
	var anchor types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("place_before"), &anchor)...)
	if !anchor.IsNull() && !anchor.IsUnknown() && !objectID.MatchString(anchor.ValueString()) {
		resp.Diagnostics.AddAttributeError(path.Root("place_before"), "Invalid position anchor", "Supply a RouterOS object ID or omit this attribute.")
	}
}
