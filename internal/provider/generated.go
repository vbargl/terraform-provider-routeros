package provider

//go:generate go run ../generator generate -schema ../../schema/routeros-7.25.2.json -resources ../../schema/resources.json -out generated_menus.go -docs ../../docs/resources

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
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

// fieldMode is how an attribute is managed. A loose attribute is managed
// only when configured. The other modes come from allowlist overrides.
type fieldMode int

const (
	looseField fieldMode = iota
	requiredField
	optionalField
	computedField
	// writeOnlyField is sent but never read or stored. Its attribute
	// <attr>_version triggers a resend.
	writeOnlyField
	// requiredWriteOnlyField is a write-only field that must be configured.
	requiredWriteOnlyField
	// groupField names the entries an owned group owns.
	groupField
	// keyField keys the entries of an owned group.
	keyField
)

type generatedField struct {
	attr, field, description string
	kind                     fieldKind
	mode                     fieldMode
	// defaultValue applies to an omitted optional field.
	defaultValue string
	// empty is the value that an empty router value stands for.
	empty      string
	normalizer string
	values     []string
	validate   []string
	// present requires a computed value on every read.
	present bool
	// replace requires replacement when the value changes.
	replace bool
	// list is a list of names, sent comma-separated, compared regardless of order.
	list bool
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
	// ownedGroupPattern owns every entry with one group name, keyed by a field.
	ownedGroupPattern
	// lifecyclePattern is a list object with a run state changed by commands.
	lifecyclePattern
	// itemPattern adopts one object of a fixed set by its key, such as an
	// /ip/service entry. It is never added or removed.
	itemPattern
)

// generatedMenu describes a resource derived from the RouterOS command tree.
type generatedMenu struct {
	name, menu, description string
	pattern                 pattern
	dynamic                 bool
	// strict resources manage exactly their listed fields. Required and
	// optional fields are always sent; optional ones have defaults.
	strict bool
	// id is the fixed state ID of a settings resource.
	id        string
	checks    []string
	lifecycle *lifecycleSpec
	// afterAdd runs on a new object, for example to sign a certificate.
	addCommand *menuCommand
	// unset clears a property with the unset command. RouterOS rejects an
	// empty value for some properties, such as in-interface.
	unset bool
	// afterWrite runs after every create, update and delete, for example to
	// flush the DNS cache after a static record changes.
	afterWrite string
	fields     []generatedField
}

// menuCommand runs command with the object ID as argument.
type menuCommand struct{ command, argument string }

func (f generatedField) writeOnly() bool {
	return f.mode == writeOnlyField || f.mode == requiredWriteOnlyField
}

func (m generatedMenu) item() bool      { return m.pattern == itemPattern }
func (m generatedMenu) ordered() bool   { return m.pattern == orderedListPattern }
func (m generatedMenu) singleton() bool { return m.pattern == settingsPattern }

// settingsID is the state ID of a settings resource.
func (m generatedMenu) settingsID() string {
	if m.id != "" {
		return m.id
	}
	return m.menu
}

func (m generatedMenu) field(name string) (generatedField, bool) {
	for _, f := range m.fields {
		if f.field == name {
			return f, true
		}
	}
	return generatedField{}, false
}

type generatedObject struct {
	dnsRefreshDomains map[string]bool
	generatedMenu
	client   commandRunner
	menuLock *sync.Mutex
}

// normalize returns the form in which router and configured values compare.
func (f generatedField) normalize(value string) string {
	if f.mode != looseField || f.normalizer != "" {
		if value == "" && f.empty != "" {
			value = f.empty
		}
		if normalizer, ok := normalizers[f.normalizer]; ok {
			return normalizer(value)
		}
		return value
	}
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

// sent is the form of a value that RouterOS needs. RouterOS merges a policy
// set into the current one, so every policy that is not granted is negated.
func (f generatedField) sent(value string) string {
	if f.normalizer != "policy-set" {
		return value
	}
	granted := strings.Split(normalizers["policy-set"](value), ",")
	words := slices.DeleteFunc(granted, func(policy string) bool { return policy == "" })
	for _, policy := range f.values {
		if !slices.Contains(granted, policy) {
			words = append(words, "!"+policy)
		}
	}
	return strings.Join(words, ",")
}

// normalize compares a value of the named RouterOS property.
func (r *generatedObject) normalize(field, value string) string {
	if field == "place-before" {
		return strings.ToUpper(value)
	}
	if f, ok := r.field(field); ok {
		return f.normalize(value)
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
		description := strings.TrimSpace(f.description + " RouterOS property " + f.field + ".")
		switch {
		case f.list:
			attributes[f.attr] = listAttribute(f, description)
		case f.mode == keyField:
			attributes[f.attr] = schema.StringAttribute{Required: true, Description: description,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}}
		case f.mode == requiredField:
			attributes[f.attr] = schema.StringAttribute{Required: true, Description: description, PlanModifiers: stringModifiers(f, nil)}
		case f.mode == optionalField:
			attributes[f.attr] = schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(f.defaultValue), Description: description,
				PlanModifiers: stringModifiers(f, nil)}
		case f.writeOnly():
			attributes[f.attr] = schema.StringAttribute{Optional: f.mode == writeOnlyField, Required: f.mode == requiredWriteOnlyField, Sensitive: true, WriteOnly: true,
				Description: f.description + " Write-only: never stored in plan or state. Sent on create and whenever " + f.attr + "_version changes."}
			attributes[f.attr+"_version"] = schema.StringAttribute{Optional: true,
				Description: "Change this value to send " + f.attr + " again, for example after rotating it."}
		default:
			attributes[f.attr] = schema.StringAttribute{Optional: f.mode == looseField, Computed: true, Description: description,
				PlanModifiers: stringModifiers(f, []planmodifier.String{stringplanmodifier.UseStateForUnknown()})}
		}
	}
	if r.menu == dnsStaticMenu {
		attributes["refresh_parent_ids"] = schema.SetAttribute{Optional: true, ElementType: types.StringType, Description: "Explicit IDs of static DNS parent records whose existing name or regexp may be reasserted in list order after this resource is written. Use references to managed parent resources. Requires place_before. Disabled and dynamic records are never refreshed."}
	}
	r.lifecycleSchema(attributes)
	if r.ordered() {
		attributes["place_before"] = schema.StringAttribute{Optional: true, Description: "ID of an object that must appear later in the same menu. Omit to leave position unmanaged."}
	}
	summary := r.description
	if summary == "" {
		summary = "Manage objects in the RouterOS " + r.menu + " menu."
		if r.singleton() {
			summary = "Manage the settings of the RouterOS " + r.menu + " menu. Destroying the resource leaves the settings unchanged."
		}
		summary += " Generated from the RouterOS " + generatedSchemaVersion + " command tree. Omitted attributes are not managed."
	}
	resp.Schema = schema.Schema{Attributes: attributes, Description: summary}
}

func (r *generatedObject) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client, _ = req.ProviderData.(commandRunner)
	if client, ok := req.ProviderData.(*routerClient); ok && r.ordered() {
		r.dnsRefreshDomains = client.dnsRefreshDomains
		r.menuLock = orderedMenuLock(client.address, r.menu)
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
	var fields []string
	for _, f := range r.fields {
		if !f.writeOnly() {
			fields = append(fields, f.field)
		}
	}
	if r.singleton() {
		// The projection keeps write-only and unmanaged secret properties out of the reply.
		rows, _, err := r.client.run(ctx, append(words, "=.proplist="+strings.Join(fields, ","))...)
		if err != nil {
			return nil, err
		}
		if len(rows) != 1 {
			return nil, fmt.Errorf("RouterOS did not return the %s settings; check that the package providing them is enabled", r.menu)
		}
		return rows[0], nil
	}
	if r.item() {
		return r.readItem(ctx, id, append([]string{".id"}, fields...))
	}
	if !objectID.MatchString(id) {
		return nil, errors.New("expected a RouterOS object ID")
	}
	fields = append([]string{".id"}, fields...)
	if r.lifecycle != nil {
		fields = append(fields, r.lifecycle.flags...)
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
		for _, f := range r.fields {
			if f.present && row[f.field] == "" {
				return nil, fmt.Errorf("RouterOS did not expose %s", f.attr)
			}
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

// readItem finds the one static item with the key value name. Dynamic items,
// such as a second api service, can share the name and are skipped.
func (r *generatedObject) readItem(ctx context.Context, name string, fields []string) (map[string]string, error) {
	key := r.key()
	if r.dynamic {
		fields = append(fields, "dynamic")
	}
	rows, _, err := r.client.run(ctx, r.menu+"/print", "=.proplist="+strings.Join(fields, ","), "?"+key.field+"="+name)
	if err != nil {
		return nil, err
	}
	rows = slices.DeleteFunc(rows, func(row map[string]string) bool {
		return row[key.field] != name || row["dynamic"] == "true" || row["dynamic"] == "yes"
	})
	switch len(rows) {
	case 0:
		return nil, nil
	case 1:
		return rows[0], nil
	}
	return nil, fmt.Errorf("RouterOS has %d items named %s in %s", len(rows), name, r.menu)
}

// key is the field that identifies an item.
func (r *generatedObject) key() generatedField {
	for _, f := range r.fields {
		if f.mode == keyField {
			return f
		}
	}
	return generatedField{}
}

// store writes the row to state. A strict attribute keeps its prior spelling
// when it means the same value. A loose property that RouterOS omits keeps
// its prior value, because RouterOS leaves out some properties at their
// default. Loose attributes in planned keep their planned value: a write can
// change unmanaged properties, and the next refresh records them.
func (r *generatedObject) store(ctx context.Context, state *tfsdk.State, prior objectAttributes, id string, row map[string]string, planned map[string]bool, diagnostics *diag.Diagnostics) {
	diagnostics.Append(state.SetAttribute(ctx, path.Root("id"), types.StringValue(id))...)
	for _, f := range r.fields {
		if f.list {
			storeList(ctx, state, prior, f, row, diagnostics)
			continue
		}
		if f.writeOnly() {
			var version types.String
			diagnostics.Append(prior.GetAttribute(ctx, path.Root(f.attr+"_version"), &version)...)
			diagnostics.Append(state.SetAttribute(ctx, path.Root(f.attr+"_version"), version)...)
			diagnostics.Append(state.SetAttribute(ctx, path.Root(f.attr), types.StringNull())...)
			continue
		}
		var before types.String
		diagnostics.Append(prior.GetAttribute(ctx, path.Root(f.attr), &before)...)
		known := !before.IsNull() && !before.IsUnknown()
		value, present := row[f.field]
		switch {
		case f.mode != looseField && compareOnlyNormalizers[f.normalizer]:
			// The normalized form only compares; state keeps the router spelling.
			if known && f.normalize(value) == f.normalize(before.ValueString()) {
				value = before.ValueString()
			}
		case f.mode != looseField:
			value = f.normalize(value)
			if known && value == f.normalize(before.ValueString()) {
				value = before.ValueString()
			}
		case known && planned[f.attr]:
			value = before.ValueString()
		case !present && known:
			value = before.ValueString()
		case known && f.normalize(value) == f.normalize(before.ValueString()):
			value = before.ValueString()
		case canonicalNormalizers[f.normalizer]:
			// Record the canonical form, for example 192.0.2.1/32 for 192.0.2.1.
			value = f.normalize(value)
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
			anchor = types.StringValue(strings.ToUpper(row["place-before"]))
			if strings.EqualFold(before.ValueString(), row["place-before"]) {
				anchor = before
			}
		}
		diagnostics.Append(state.SetAttribute(ctx, path.Root("place_before"), anchor)...)
	}
	r.storeLifecycle(ctx, state, row, diagnostics)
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

// observed is the router value of a field. A loose property that RouterOS
// omits is at its default, which state recorded when it was last written.
func (r *generatedObject) observed(ctx context.Context, prior *tfsdk.State, row map[string]string, f generatedField) string {
	if value, present := row[f.field]; present || prior == nil || f.mode != looseField {
		return value
	}
	var before types.String
	prior.GetAttribute(ctx, path.Root(f.attr), &before)
	return before.ValueString()
}

func (r *generatedObject) write(ctx context.Context, config tfsdk.Config, plan tfsdk.Plan, prior *tfsdk.State, state *tfsdk.State, id string, diagnostics *diag.Diagnostics) {
	if !r.ready(diagnostics) {
		return
	}
	defer r.lock()()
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
	if r.singleton() {
		id = r.settingsID()
	}
	if r.item() && id == "" {
		// An item is adopted, never added.
		var key types.String
		diagnostics.Append(plan.GetAttribute(ctx, path.Root(r.key().attr), &key)...)
		id = key.ValueString()
		if row, err := r.read(ctx, id, ""); err != nil || row == nil {
			detail := fmt.Sprintf("RouterOS has no %s item named %s.", r.menu, id)
			if err != nil {
				detail = err.Error()
			}
			diagnostics.AddError("RouterOS item unavailable", detail)
			return
		}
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
	switch {
	case command == "set" && r.item():
		words = append(words, "=.id="+current[".id"])
	case command == "set" && !r.singleton():
		words = append(words, "=.id="+id)
	}
	values := map[string]string{}
	omitted := map[string]bool{}
	var clears []string
	for _, f := range r.fields {
		if f.mode == computedField || f.mode == keyField {
			continue
		}
		if f.writeOnly() {
			if word := r.writeOnly(ctx, config, plan, prior, f, diagnostics); word != "" {
				words = append(words, word)
			}
			continue
		}
		if f.list {
			value, names := list(ctx, config, f, diagnostics)
			if value.IsNull() || value.IsUnknown() {
				omitted[f.attr] = true
				continue
			}
			values[f.field] = strings.Join(names, ",")
			if (command == "add" && len(names) > 0) || (command == "set" && !sameNames(names, splitList(current[f.field]))) {
				words = append(words, "="+f.field+"="+values[f.field])
			}
			continue
		}
		// Strict values come from the plan, which includes defaults. Loose
		// values come from the configuration: the plan also carries values
		// of omitted attributes from state.
		var value types.String
		if f.mode == looseField {
			diagnostics.Append(config.GetAttribute(ctx, path.Root(f.attr), &value)...)
		} else {
			diagnostics.Append(plan.GetAttribute(ctx, path.Root(f.attr), &value)...)
		}
		switch {
		case value.IsNull(), value.IsUnknown() && f.mode == looseField:
			// Terraform knows every configured value at apply time.
			omitted[f.attr] = true
			continue
		case value.IsUnknown():
			diagnostics.AddError("Unknown RouterOS setting", fmt.Sprintf("The value of %s must be known before writing the object.", f.attr))
			continue
		}
		values[f.field] = value.ValueString()
		switch {
		case command == "add" && value.ValueString() == "":
			// Let RouterOS apply its default.
		case command == "set" && f.normalize(r.observed(ctx, prior, current, f)) == f.normalize(value.ValueString()):
			// Send only changes.
		case command == "set" && value.ValueString() == "" && r.unset:
			clears = append(clears, f.field)
		default:
			words = append(words, "="+f.field+"="+f.sent(value.ValueString()))
		}
	}
	if diagnostics.HasError() {
		return
	}
	r.validateValues(values, nil, diagnostics)
	for _, name := range r.checks {
		if check, ok := applyChecks[name]; ok && !diagnostics.HasError() {
			check(ctx, r.client, values, diagnostics)
		}
	}
	if command == "add" && !anchor.IsNull() && anchor.ValueString() != "" {
		words = append(words, "=place-before="+strings.ToUpper(anchor.ValueString()))
	}
	if diagnostics.HasError() {
		return
	}
	needsMove := r.ordered() && command == "set" && !anchor.IsNull() && current["place-before"] == ""
	move := func() bool {
		_, _, err := r.client.run(ctx, r.menu+"/move", "=numbers="+id, "=destination="+strings.ToUpper(anchor.ValueString()))
		if err != nil {
			diagnostics.AddError("Move RouterOS object", err.Error())
		}
		return err == nil
	}
	// Move an object that should be enabled before applying its settings. A
	// failed move must not enable a rule at the old position.
	if needsMove && values["disabled"] == "no" {
		if !move() {
			return
		}
		position, err := r.read(ctx, id, anchor.ValueString())
		if err != nil || position["place-before"] == "" {
			diagnostics.AddError("Verify RouterOS rule position", "The rule's position could not be verified. Rule settings were left untouched.")
			return
		}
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
			// Keep a known binding if the subsequent read fails.
			diagnostics.Append(state.Set(ctx, plan.Raw)...)
			for _, f := range r.fields {
				if f.list {
					if value, _ := list(ctx, plan, f, diagnostics); value.IsUnknown() {
						diagnostics.Append(state.SetAttribute(ctx, path.Root(f.attr), types.ListNull(types.StringType))...)
					}
					continue
				}
				var value types.String
				diagnostics.Append(plan.GetAttribute(ctx, path.Root(f.attr), &value)...)
				if value.IsUnknown() {
					diagnostics.Append(state.SetAttribute(ctx, path.Root(f.attr), types.StringNull())...)
				}
			}
			diagnostics.Append(state.SetAttribute(ctx, path.Root("id"), types.StringValue(id))...)
			if r.addCommand != nil {
				if _, _, err := r.client.run(ctx, r.menu+"/"+r.addCommand.command, "="+r.addCommand.argument+"="+id); err != nil {
					diagnostics.AddError("RouterOS "+r.addCommand.command+" failed", err.Error()+". The object was created and its ID retained; it is replaced on the next apply.")
					return
				}
			}
			if r.lifecycle != nil {
				// Keep the binding even if preparation fails, so Terraform taints the object instead of losing it.
				diagnostics.Append(state.SetAttribute(ctx, path.Root("state"), types.StringValue("unknown"))...)
				if r.afterAdd(ctx, id, plan, diagnostics); diagnostics.HasError() {
					return
				}
			}
		}
	}
	if r.lifecycle != nil && command == "set" {
		if r.afterSet(ctx, id, plan, current, diagnostics); diagnostics.HasError() {
			return
		}
	}
	for _, field := range clears {
		words := []string{r.menu + "/unset", "=value-name=" + field}
		if !r.singleton() {
			target := id
			if r.item() {
				target = current[".id"]
			}
			words = append(words, "=numbers="+target)
		}
		if _, _, err := r.client.run(ctx, words...); err != nil {
			diagnostics.AddError("Clear RouterOS setting", fmt.Sprintf("%s could not be cleared: %s", field, err))
			return
		}
	}
	// An object that should be disabled, or whose state is unmanaged, moves after the write.
	if needsMove && values["disabled"] != "no" && !move() {
		return
	}
	row, err := r.read(ctx, id, anchor.ValueString())
	if err != nil || row == nil {
		detail := fmt.Sprintf("Object %s could not be read after the write.", id)
		if err != nil {
			detail += " " + err.Error()
		}
		if command == "add" {
			detail += " Its ID was retained. Refresh before applying again."
			for _, f := range r.fields {
				if f.mode == computedField {
					detail += fmt.Sprintf(" The %s output is null until refresh succeeds. Do not deploy dependent configuration from this result.", f.attr)
				}
			}
			diagnostics.AddWarning("RouterOS object was created but could not be verified", detail)
		} else {
			diagnostics.AddError("Verify RouterOS object", detail)
		}
		return
	}
	r.store(ctx, state, plan, id, row, omitted, diagnostics)
	if r.menu == dnsStaticMenu {
		var parents, before types.Set
		diagnostics.Append(plan.GetAttribute(ctx, path.Root("refresh_parent_ids"), &parents)...)
		diagnostics.Append(state.SetAttribute(ctx, path.Root("refresh_parent_ids"), parents)...)
		if prior != nil {
			diagnostics.Append(prior.GetAttribute(ctx, path.Root("refresh_parent_ids"), &before)...)
		}
		changed := command == "add" || len(words) > minimum || len(clears) > 0 || needsMove || !parents.Equal(before)
		if prior != nil {
			var priorAnchor types.String
			diagnostics.Append(prior.GetAttribute(ctx, path.Root("place_before"), &priorAnchor)...)
			changed = changed || !anchor.Equal(priorAnchor)
		}
		if changed && !anchor.IsNull() && !diagnostics.HasError() {
			if err := r.refreshDNSParents(ctx, id, parents); err != nil {
				// Keep an unsatisfied anchor in state so refresh/reapply retries even
				// though the visible API order may already be correct.
				diagnostics.Append(state.SetAttribute(ctx, path.Root("place_before"), types.StringNull())...)
				diagnostics.AddError("Refresh DNS parent matchers", err.Error())
			}
		}
	}
}

// writeOnly returns the word that sends a write-only value, or "" when it is
// not configured or its version did not change since the last write.
func (r *generatedObject) writeOnly(ctx context.Context, config tfsdk.Config, plan tfsdk.Plan, prior *tfsdk.State, f generatedField, diagnostics *diag.Diagnostics) string {
	var value, version, priorVersion types.String
	diagnostics.Append(config.GetAttribute(ctx, path.Root(f.attr), &value)...)
	diagnostics.Append(plan.GetAttribute(ctx, path.Root(f.attr+"_version"), &version)...)
	if prior != nil {
		diagnostics.Append(prior.GetAttribute(ctx, path.Root(f.attr+"_version"), &priorVersion)...)
	}
	if value.IsNull() || value.IsUnknown() || (prior != nil && version.Equal(priorVersion)) {
		return ""
	}
	return "=" + f.field + "=" + value.ValueString()
}

// runAfterWrite runs the configured action. A failure only warns: the write itself succeeded.
func (r *generatedObject) runAfterWrite(ctx context.Context, diagnostics *diag.Diagnostics) {
	if r.afterWrite == "" || diagnostics.HasError() {
		return
	}
	if _, _, err := r.client.run(ctx, r.afterWrite); err != nil {
		diagnostics.AddWarning("RouterOS "+r.afterWrite+" failed", err.Error()+". The change was applied; run "+r.afterWrite+" on the router.")
	}
}

func (r *generatedObject) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	r.write(ctx, req.Config, req.Plan, nil, &resp.State, "", &resp.Diagnostics)
	r.runAfterWrite(ctx, &resp.Diagnostics)
}

func (r *generatedObject) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var id types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	if !resp.Diagnostics.HasError() {
		r.write(ctx, req.Config, req.Plan, &req.State, &resp.State, id.ValueString(), &resp.Diagnostics)
		r.runAfterWrite(ctx, &resp.Diagnostics)
	}
}

func (r *generatedObject) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.item() {
		resp.Diagnostics.AddWarning("RouterOS item left on the router",
			"routeros_"+r.name+" was removed from state only. The router keeps the item and its settings; change them on the router if needed.")
		return
	}
	if r.singleton() {
		resp.Diagnostics.AddWarning("RouterOS settings left on the router",
			"routeros_"+r.name+" was removed from state only. The router keeps its "+r.menu+" settings; change them on the router if needed.")
		return
	}
	if !r.ready(&resp.Diagnostics) {
		return
	}
	var id types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	defer r.lock()()
	if r.lifecycle != nil {
		r.deleteLifecycle(ctx, id.ValueString(), &resp.Diagnostics)
		return
	}
	row, err := r.read(ctx, id.ValueString(), "")
	if err == nil && row != nil {
		_, _, err = r.client.run(ctx, r.menu+"/remove", "=.id="+row[".id"])
	}
	if err != nil {
		resp.Diagnostics.AddError("Delete RouterOS object", err.Error())
	}
	r.runAfterWrite(ctx, &resp.Diagnostics)
}

func (r *generatedObject) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id := strings.ToUpper(req.ID)
	switch {
	case r.item() && req.ID != "":
		id = req.ID
	case r.singleton() && req.ID == r.settingsID():
		id = req.ID
	case r.singleton():
		resp.Diagnostics.AddError("Invalid import ID", "Import the settings with the ID "+r.settingsID()+".")
		return
	case !objectID.MatchString(req.ID):
		resp.Diagnostics.AddError("Invalid RouterOS object ID", "Use the RouterOS API ID, for example *A.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), types.StringValue(id))...)
}

func (r *generatedObject) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	values := map[string]string{}
	unknown := map[string]bool{}
	for _, f := range r.fields {
		if f.mode == computedField || f.mode == keyField {
			continue
		}
		if f.list {
			r.validateList(ctx, req.Config, f, &resp.Diagnostics)
			continue
		}
		var value types.String
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(f.attr), &value)...)
		if f.writeOnly() {
			var version types.String
			resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(f.attr+"_version"), &version)...)
			if !value.IsNull() && version.IsNull() {
				resp.Diagnostics.AddAttributeError(path.Root(f.attr+"_version"), "Version required",
					"Set "+f.attr+"_version with "+f.attr+" so that a changed value can be sent again.")
			}
			continue
		}
		switch {
		case value.IsUnknown():
			unknown[f.field] = true
		case !value.IsNull():
			values[f.field] = value.ValueString()
		}
	}
	if r.ordered() {
		var anchor types.String
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("place_before"), &anchor)...)
		if !anchor.IsNull() && !anchor.IsUnknown() && !objectID.MatchString(anchor.ValueString()) {
			resp.Diagnostics.AddAttributeError(path.Root("place_before"), "Invalid position anchor", "Supply a RouterOS object ID or omit this attribute.")
		}
	}
	if r.menu == dnsStaticMenu {
		r.validateDNSParents(ctx, req.Config, &resp.Diagnostics)
	}
	if r.lifecycle != nil {
		var running types.String
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("running"), &running)...)
		if !running.IsNull() && !running.IsUnknown() && running.ValueString() != "yes" && running.ValueString() != "no" {
			resp.Diagnostics.AddAttributeError(path.Root("running"), "Invalid running value", "Use yes or no.")
		}
	}
	if !resp.Diagnostics.HasError() {
		r.validateValues(values, unknown, &resp.Diagnostics)
	}
}

// validateList requires distinct names that fit a comma-separated value.
func (r *generatedObject) validateList(ctx context.Context, config tfsdk.Config, f generatedField, diagnostics *diag.Diagnostics) {
	var value types.List
	diagnostics.Append(config.GetAttribute(ctx, path.Root(f.attr), &value)...)
	if value.IsNull() || value.IsUnknown() {
		return
	}
	seen := map[string]bool{}
	for _, element := range value.Elements() {
		name, ok := element.(types.String)
		if !ok || name.IsUnknown() {
			continue
		}
		if !listName.MatchString(name.ValueString()) || seen[name.ValueString()] {
			diagnostics.AddAttributeError(path.Root(f.attr), "Invalid list reference", "Use distinct, non-empty names without commas or spaces.")
			return
		}
		seen[name.ValueString()] = true
	}
}

// validateValues checks known values against the field and resource rules.
func (r *generatedObject) validateValues(values map[string]string, unknown map[string]bool, diagnostics *diag.Diagnostics) {
	for _, f := range r.fields {
		value, known := values[f.field]
		if !known {
			continue
		}
		at := path.Root(f.attr)
		switch {
		case value == "" && f.mode == requiredField:
			diagnostics.AddAttributeError(at, "Empty required RouterOS setting", "Supply a value.")
			continue
		case value == "" && f.mode == optionalField && f.defaultValue != "":
			diagnostics.AddAttributeError(at, "Empty RouterOS setting", "Supply a value or omit the attribute to use its default.")
			continue
		case value == "":
			continue
		}
		if len(f.values) > 0 {
			candidates := []string{value}
			switch f.normalizer {
			case "state-set":
				candidates = strings.Split(strings.TrimPrefix(value, "!"), ",")
			case "policy-set":
				candidates = nil
				for _, policy := range strings.Split(value, ",") {
					candidates = append(candidates, strings.TrimPrefix(policy, "!"))
				}
			}
			for _, candidate := range candidates {
				if !slices.Contains(f.values, candidate) {
					diagnostics.AddAttributeError(at, "Invalid "+f.attr+" value", "Use "+strings.Join(f.values, ", ")+".")
					break
				}
			}
		}
		for _, name := range f.validate {
			if ok, summary, detail := validators[name](value); !ok {
				diagnostics.AddAttributeError(at, summary, detail)
			}
		}
	}
	for _, name := range r.checks {
		if check, ok := checks[name]; ok {
			check(values, unknown, diagnostics)
		}
	}
}
