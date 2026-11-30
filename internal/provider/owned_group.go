package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	tfattr "github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// An owned group exclusively owns every RouterOS entry whose group field has
// its name, for example env variables in /container/envs with one list name.
// Entries are keyed by the key field, so a map in the configuration cannot
// hold duplicates. Entries are converged one by one.
type ownedGroup struct {
	generatedMenu
	client   commandRunner
	menuLock *sync.Mutex
}

// entries maps the key to the entry's other fields.
type entries map[string]map[string]string

func (r *ownedGroup) role(mode fieldMode) generatedField {
	for _, f := range r.fields {
		if f.mode == mode {
			return f
		}
	}
	return generatedField{}
}

// values are the fields of one entry besides the group and the key.
func (r *ownedGroup) values() []generatedField {
	var result []generatedField
	for _, f := range r.fields {
		if f.mode != groupField && f.mode != keyField {
			result = append(result, f)
		}
	}
	return result
}

// nested reports whether an entry is an object rather than a single string.
func (r *ownedGroup) nested() bool { return len(r.values()) > 1 }

func (r *ownedGroup) entryType() types.ObjectType {
	attributes := map[string]tfattr.Type{}
	for _, f := range r.values() {
		attributes[f.attr] = types.StringType
	}
	return types.ObjectType{AttrTypes: attributes}
}

func (r *ownedGroup) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + r.name
}

func (r *ownedGroup) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	group, key := r.role(groupField), r.role(keyField)
	attributes := map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		group.attr: schema.StringAttribute{Required: true, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			Description: group.description},
	}
	if r.nested() {
		nested := map[string]schema.Attribute{}
		for _, f := range r.values() {
			nested[f.attr] = schema.StringAttribute{Required: true, Description: f.description}
		}
		attributes[key.attr] = schema.MapNestedAttribute{Required: true, Description: key.description,
			NestedObject: schema.NestedAttributeObject{Attributes: nested}}
	} else {
		attributes[key.attr] = schema.MapAttribute{ElementType: types.StringType, Required: true, Description: key.description}
	}
	resp.Schema = schema.Schema{Description: r.description, Attributes: attributes}
}

func (r *ownedGroup) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	r.client, _ = req.ProviderData.(commandRunner)
	if client, ok := req.ProviderData.(*routerClient); ok {
		r.menuLock = orderedMenuLock(client.address, r.menu)
	}
}

// desired reads the configured map from a plan, state or config.
func (r *ownedGroup) desired(ctx context.Context, source objectAttributes, diagnostics *diag.Diagnostics) (entries, bool) {
	var values types.Map
	diagnostics.Append(source.GetAttribute(ctx, path.Root(r.role(keyField).attr), &values)...)
	if values.IsNull() || values.IsUnknown() {
		return nil, false
	}
	result := entries{}
	for key, value := range values.Elements() {
		entry := map[string]string{}
		if !r.nested() {
			text, ok := value.(types.String)
			if !ok || text.IsUnknown() {
				return nil, false
			}
			entry[r.values()[0].field] = text.ValueString()
			result[key] = entry
			continue
		}
		object, ok := value.(types.Object)
		if !ok || object.IsUnknown() {
			return nil, false
		}
		for _, f := range r.values() {
			text, ok := object.Attributes()[f.attr].(types.String)
			if !ok || text.IsUnknown() {
				return nil, false
			}
			entry[f.field] = text.ValueString()
		}
		result[key] = entry
	}
	return result, true
}

func (r *ownedGroup) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	group, key := r.role(groupField), r.role(keyField)
	var name types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(group.attr), &name)...)
	if !name.IsNull() && !name.IsUnknown() && !listName.MatchString(name.ValueString()) {
		resp.Diagnostics.AddAttributeError(path.Root(group.attr), "Invalid group name", "Use a non-empty name without commas or spaces; it can be referenced in a comma-separated value.")
	}
	values, known := r.desired(ctx, req.Config, &resp.Diagnostics)
	if !known {
		return
	}
	at := path.Root(key.attr)
	if len(values) == 0 {
		resp.Diagnostics.AddAttributeError(at, "Empty group", "A RouterOS group exists only through its entries. Configure at least one entry.")
	}
	for entryKey, entry := range values {
		for _, name := range key.validate {
			if ok, summary, detail := validators[name](entryKey); !ok {
				resp.Diagnostics.AddAttributeError(at.AtMapKey(entryKey), summary, detail)
			}
		}
		for _, f := range r.values() {
			fieldPath := at.AtMapKey(entryKey)
			if r.nested() {
				fieldPath = fieldPath.AtName(f.attr)
			}
			value := entry[f.field]
			if len(f.values) > 0 && !slices.Contains(f.values, value) {
				resp.Diagnostics.AddAttributeError(fieldPath, "Invalid "+f.attr+" value", "Use "+strings.Join(f.values, ", ")+".")
			}
			for _, name := range f.validate {
				if ok, summary, detail := validators[name](value); !ok {
					resp.Diagnostics.AddAttributeError(fieldPath, summary, detail)
				}
			}
		}
	}
}

func (r *ownedGroup) rows(ctx context.Context, name string) ([]map[string]string, error) {
	group, key := r.role(groupField).field, r.role(keyField).field
	fields := []string{".id", group, key}
	for _, f := range r.values() {
		fields = append(fields, f.field)
	}
	fields = append(fields, "disabled")
	rows, _, err := r.client.run(ctx, r.menu+"/print", "=.proplist="+strings.Join(fields, ","), "?"+group+"="+name)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(rows, func(row map[string]string) bool { return row[group] != name }), nil
}

// observed returns the enabled entries. A key that appears more than once, or a
// disabled entry, is left out so that the plan shows drift and an apply converges it.
func (r *ownedGroup) observed(rows []map[string]string) entries {
	key := r.role(keyField).field
	result, count := entries{}, map[string]int{}
	for _, row := range rows {
		count[row[key]]++
	}
	for _, row := range rows {
		if count[row[key]] > 1 || row["disabled"] == "true" || row["disabled"] == "yes" {
			continue
		}
		entry := map[string]string{}
		for _, f := range r.values() {
			entry[f.field] = row[f.field]
		}
		result[row[key]] = entry
	}
	return result
}

// converge removes, updates and adds entries until the group equals want.
func (r *ownedGroup) converge(ctx context.Context, name string, want entries, rows []map[string]string) error {
	group, key := r.role(groupField).field, r.role(keyField).field
	kept := map[string]bool{}
	for _, row := range rows {
		entry, wanted := want[row[key]]
		if !wanted || kept[row[key]] {
			if _, _, err := r.client.run(ctx, r.menu+"/remove", "=.id="+row[".id"]); err != nil {
				return err
			}
			continue
		}
		kept[row[key]] = true
		words := []string{r.menu + "/set", "=.id=" + row[".id"]}
		for _, f := range r.values() {
			if row[f.field] != entry[f.field] {
				words = append(words, "="+f.field+"="+entry[f.field])
			}
		}
		if row["disabled"] == "true" || row["disabled"] == "yes" {
			words = append(words, "=disabled=no")
		}
		if len(words) > 2 {
			if _, _, err := r.client.run(ctx, words...); err != nil {
				return err
			}
		}
	}
	keys := make([]string, 0, len(want))
	for entryKey := range want {
		if !kept[entryKey] {
			keys = append(keys, entryKey)
		}
	}
	slices.Sort(keys)
	for _, entryKey := range keys {
		words := []string{r.menu + "/add", "=" + group + "=" + name, "=" + key + "=" + entryKey}
		for _, f := range r.values() {
			words = append(words, "="+f.field+"="+want[entryKey][f.field])
		}
		if _, _, err := r.client.run(ctx, words...); err != nil {
			return err
		}
	}
	return nil
}

func (r *ownedGroup) store(ctx context.Context, state *tfsdk.State, name string, values entries, diagnostics *diag.Diagnostics) {
	diagnostics.Append(state.SetAttribute(ctx, path.Root("id"), types.StringValue(name))...)
	diagnostics.Append(state.SetAttribute(ctx, path.Root(r.role(groupField).attr), types.StringValue(name))...)
	at := path.Root(r.role(keyField).attr)
	elements := map[string]tfattr.Value{}
	for key, entry := range values {
		if !r.nested() {
			elements[key] = types.StringValue(entry[r.values()[0].field])
			continue
		}
		attributes := map[string]tfattr.Value{}
		for _, f := range r.values() {
			attributes[f.attr] = types.StringValue(entry[f.field])
		}
		object, d := types.ObjectValue(r.entryType().AttrTypes, attributes)
		diagnostics.Append(d...)
		elements[key] = object
	}
	var elementType tfattr.Type = types.StringType
	if r.nested() {
		elementType = r.entryType()
	}
	value, d := types.MapValue(elementType, elements)
	diagnostics.Append(d...)
	diagnostics.Append(state.SetAttribute(ctx, at, value)...)
}

func (r *ownedGroup) ready(diagnostics *diag.Diagnostics) bool {
	if r.client == nil {
		diagnostics.AddError("Managed RouterOS access required", "Use a provider configuration with ephemeral_access disabled.")
	}
	return r.client != nil
}

func (r *ownedGroup) lock() func() {
	if r.menuLock == nil {
		return func() {}
	}
	r.menuLock.Lock()
	return r.menuLock.Unlock
}

func (r *ownedGroup) write(ctx context.Context, plan tfsdk.Plan, state *tfsdk.State, creating bool, diagnostics *diag.Diagnostics) {
	if !r.ready(diagnostics) {
		return
	}
	group := r.role(groupField)
	var name types.String
	diagnostics.Append(plan.GetAttribute(ctx, path.Root(group.attr), &name)...)
	want, known := r.desired(ctx, plan, diagnostics)
	if diagnostics.HasError() {
		return
	}
	if !known {
		diagnostics.AddError("Unknown group entries", "All entries must be known before writing the group.")
		return
	}
	defer r.lock()()
	rows, err := r.rows(ctx, name.ValueString())
	if err != nil {
		diagnostics.AddError("Read RouterOS group", err.Error())
		return
	}
	if creating && len(rows) > 0 {
		diagnostics.AddAttributeError(path.Root(group.attr), "Group already exists",
			fmt.Sprintf("RouterOS already has %d entries in %s %q. Import the group (terraform import with its name) instead of creating it.", len(rows), r.menu, name.ValueString()))
		return
	}
	if err := r.converge(ctx, name.ValueString(), want, rows); err != nil {
		diagnostics.AddError("Write RouterOS group", err.Error()+". Refresh and apply again to converge the remaining entries.")
		if creating {
			r.store(ctx, state, name.ValueString(), entries{}, diagnostics)
		}
		return
	}
	rows, err = r.rows(ctx, name.ValueString())
	if err != nil {
		diagnostics.AddError("Verify RouterOS group", err.Error())
		return
	}
	r.store(ctx, state, name.ValueString(), r.observed(rows), diagnostics)
}

func (r *ownedGroup) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	r.write(ctx, req.Plan, &resp.State, true, &resp.Diagnostics)
}

func (r *ownedGroup) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	r.write(ctx, req.Plan, &resp.State, false, &resp.Diagnostics)
}

func (r *ownedGroup) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if !r.ready(&resp.Diagnostics) {
		return
	}
	var id types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	defer r.lock()()
	rows, err := r.rows(ctx, id.ValueString())
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Read RouterOS group", err.Error())
	case len(rows) == 0:
		resp.State.RemoveResource(ctx)
	default:
		r.store(ctx, &resp.State, id.ValueString(), r.observed(rows), &resp.Diagnostics)
	}
}

func (r *ownedGroup) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if !r.ready(&resp.Diagnostics) {
		return
	}
	var id types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	defer r.lock()()
	rows, err := r.rows(ctx, id.ValueString())
	if err == nil {
		err = r.converge(ctx, id.ValueString(), entries{}, rows)
	}
	if err != nil {
		resp.Diagnostics.AddError("Delete RouterOS group", err.Error())
	}
}

func (r *ownedGroup) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !listName.MatchString(req.ID) {
		resp.Diagnostics.AddError("Invalid group name", "Import with the RouterOS group name, for example agent.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), types.StringValue(req.ID))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(r.role(groupField).attr), types.StringValue(req.ID))...)
}
