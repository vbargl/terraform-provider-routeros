package provider

import (
	"context"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// dnsStaticRecord observes one static record. can_refresh only exports an
// explicit permission for a consuming resource; Read never writes to the router.
type dnsStaticRecord struct{ client commandRunner }

type dnsStaticRecordModel struct {
	ID               types.String `tfsdk:"id"`
	Name             types.String `tfsdk:"name"`
	CanRefresh       types.Bool   `tfsdk:"can_refresh"`
	Properties       types.Map    `tfsdk:"properties"`
	RefreshParentIDs types.Set    `tfsdk:"refresh_parent_ids"`
}

func (*dnsStaticRecord) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_ip_dns_static_record"
}

func (*dnsStaticRecord) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{Description: "Observe one static DNS record by ID or exact name. Reads never mutate the router. can_refresh exports permission only when explicitly passed to a DNS resource's refresh_parent_ids.", Attributes: map[string]schema.Attribute{
		"id":                 schema.StringAttribute{Optional: true, Computed: true, Description: "RouterOS object ID. Configure exactly one of id or name."},
		"name":               schema.StringAttribute{Optional: true, Computed: true, Description: "Exact RouterOS name. Must uniquely identify a static record; use id for ambiguous names or regexp records."},
		"can_refresh":        schema.BoolAttribute{Optional: true, Computed: true, Description: "Permit a consuming resource to refresh this record's current matcher. Defaults to false; this data source itself never performs the refresh."},
		"properties":         schema.MapAttribute{Computed: true, ElementType: types.StringType, Description: "Current readable, non-secret RouterOS properties. Defaults omitted by RouterOS may be absent."},
		"refresh_parent_ids": schema.SetAttribute{Computed: true, ElementType: types.StringType, Description: "This record's ID when can_refresh is true; otherwise an empty set. Explicitly pass this output to the child's refresh_parent_ids to authorize refresh."},
	}}
}

func (d *dnsStaticRecord) Configure(_ context.Context, req datasource.ConfigureRequest, _ *datasource.ConfigureResponse) {
	d.client, _ = req.ProviderData.(commandRunner)
}

func validateDNSRecordSelector(model dnsStaticRecordModel, diagnostics *diag.Diagnostics) {
	if model.ID.IsUnknown() || model.Name.IsUnknown() {
		return
	}
	if model.ID.IsNull() == model.Name.IsNull() {
		diagnostics.AddError("Select one DNS record", "Configure exactly one of id or name. Name must identify a unique static record.")
		return
	}
	if !model.ID.IsNull() && !objectID.MatchString(model.ID.ValueString()) {
		diagnostics.AddError("Invalid DNS record ID", "Supply a RouterOS object ID.")
	}
	if !model.Name.IsNull() && model.Name.ValueString() == "" {
		diagnostics.AddError("Invalid DNS record name", "Supply a nonempty exact name, or select a regexp record by id.")
	}
}

func (*dnsStaticRecord) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest, resp *datasource.ValidateConfigResponse) {
	var model dnsStaticRecordModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if !resp.Diagnostics.HasError() {
		validateDNSRecordSelector(model, &resp.Diagnostics)
	}
}

func (d *dnsStaticRecord) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model dnsStaticRecordModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	validateDNSRecordSelector(model, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if model.ID.IsUnknown() || model.Name.IsUnknown() || model.CanRefresh.IsUnknown() {
		resp.Diagnostics.AddError("Unknown DNS record selection", "The selector and can_refresh must be known before reading the DNS record.")
		return
	}
	if model.CanRefresh.IsNull() {
		model.CanRefresh = types.BoolValue(false)
	}
	if d.client == nil {
		resp.Diagnostics.AddError("Managed RouterOS access required", "Use a provider configuration with ephemeral_access disabled.")
		return
	}
	var fields []string
	for _, lookup := range generatedLookups {
		if lookup.menu == dnsStaticMenu {
			fields = lookup.fields
			break
		}
	}
	field, value := "name", model.Name.ValueString()
	if !model.ID.IsNull() {
		field, value = ".id", strings.ToUpper(model.ID.ValueString())
	}
	rows, _, err := d.client.run(ctx, dnsStaticMenu+"/print", "=.proplist=.id,"+strings.Join(fields, ","), "?"+field+"="+value)
	if err != nil {
		resp.Diagnostics.AddError("Read DNS record", err.Error())
		return
	}
	var matches []map[string]string
	for _, row := range rows {
		if row[field] == value && !enabledFlag(row["dynamic"]) {
			matches = append(matches, row)
		}
	}
	if len(matches) != 1 {
		resp.Diagnostics.AddError("DNS record is not unique", "Expected exactly one static record. Check the selector; use id if several records share the name.")
		return
	}
	row := matches[0]
	if !objectID.MatchString(row[".id"]) {
		resp.Diagnostics.AddError("Invalid DNS record", "RouterOS returned no valid object ID.")
		return
	}
	properties := map[string]string{}
	for _, field := range fields {
		if value, ok := row[field]; ok {
			properties[field] = value
		}
	}
	if model.ID.IsNull() {
		model.ID = types.StringValue(row[".id"])
	}
	model.Name = types.StringValue(row["name"])
	var diagnostics diag.Diagnostics
	model.Properties, diagnostics = types.MapValueFrom(ctx, types.StringType, properties)
	resp.Diagnostics.Append(diagnostics...)
	allowed := []string{}
	if model.CanRefresh.ValueBool() {
		allowed = append(allowed, row[".id"])
	}
	model.RefreshParentIDs, diagnostics = types.SetValueFrom(ctx, types.StringType, allowed)
	resp.Diagnostics.Append(diagnostics...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}
