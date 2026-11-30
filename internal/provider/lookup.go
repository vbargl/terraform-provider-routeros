package provider

import (
	"context"
	"strings"

	tfattr "github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	ds "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// generatedLookup lists the objects of a menu with their readable, non-secret
// properties, for example to find a firewall rule to anchor others to.
type generatedLookup struct {
	name, menu string
	fields     []string
}

type lookupDataSource struct {
	generatedLookup
	client commandRunner
}

func (d *lookupDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.name
}

func (d *lookupDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = ds.Schema{
		Description: "List the objects of the RouterOS " + d.menu + " menu in router order. Generated from the RouterOS " + generatedSchemaVersion + " command tree.",
		Attributes: map[string]ds.Attribute{
			"items": ds.ListAttribute{Computed: true, ElementType: types.MapType{ElemType: types.StringType},
				Description: "One map per object, in router order, with id and the RouterOS properties. A property at its default can be missing."},
		},
	}
}

func (d *lookupDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, _ *datasource.ConfigureResponse) {
	d.client, _ = req.ProviderData.(commandRunner)
}

func (d *lookupDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.client == nil {
		resp.Diagnostics.AddError("Managed RouterOS access required", "Use a provider configuration with ephemeral_access disabled.")
		return
	}
	// The projection keeps secret properties out of the reply.
	rows, _, err := d.client.run(ctx, d.menu+"/print", "=.proplist=.id,"+strings.Join(d.fields, ","))
	if err != nil {
		resp.Diagnostics.AddError("Read "+d.menu, err.Error())
		return
	}
	items := make([]tfattr.Value, 0, len(rows))
	for _, row := range rows {
		values := map[string]tfattr.Value{"id": types.StringValue(row[".id"])}
		for _, field := range d.fields {
			if value, ok := row[field]; ok {
				values[field] = types.StringValue(value)
			}
		}
		item, diagnostics := types.MapValue(types.StringType, values)
		resp.Diagnostics.Append(diagnostics...)
		items = append(items, item)
	}
	list, diagnostics := types.ListValue(types.MapType{ElemType: types.StringType}, items)
	resp.Diagnostics.Append(diagnostics...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("items"), list)...)
}
