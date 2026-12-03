package provider

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"os"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type routerProvider struct{ version string }

// New returns the constructor used by the Terraform plugin server.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &routerProvider{version: version} }
}

type providerConfig struct {
	DNSStaticRefreshParentDomains types.Set    `tfsdk:"dns_static_refresh_parent_domains"`
	Address                       types.String `tfsdk:"address"`
	CACertFile                    types.String `tfsdk:"ca_cert_file"`
	EphemeralAccess               types.Bool   `tfsdk:"ephemeral_access"`
	Username                      types.String `tfsdk:"username"`
	Password                      types.String `tfsdk:"password"`
}

func (p *routerProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName, resp.Version = "routeros", p.version
}

func (*routerProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{Attributes: map[string]schema.Attribute{
		"dns_static_refresh_parent_domains": schema.SetAttribute{Optional: true, ElementType: types.StringType, Description: "Explicitly permit reasserting the current name of enabled match-subdomain DNS static records in these domains after an ordered DNS write. Can write records outside Terraform state. Empty by default; does not change record values or disabled state."},
		"address":                           schema.StringAttribute{Required: true, Description: "API-SSL host and port."},
		"ca_cert_file":                      schema.StringAttribute{Optional: true, Description: "Additional trusted CA PEM file."},
		"ephemeral_access":                  schema.BoolAttribute{Optional: true, Description: "Select the dedicated key-reading credentials and disable managed resources for this configuration."},
		"username": schema.StringAttribute{
			Optional:    true,
			Description: "RouterOS account. Defaults to ROUTEROS_USERNAME, or ROUTEROS_EPHEMERAL_USERNAME with ephemeral_access.",
		},
		"password": schema.StringAttribute{
			Optional:  true,
			Sensitive: true,
			Description: "Password of the RouterOS account. Defaults to ROUTEROS_PASSWORD, or ROUTEROS_EPHEMERAL_PASSWORD with ephemeral_access. " +
				"Pass it from an ephemeral variable so it stays out of saved plans.",
		},
	}}
}

func (*routerProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg providerConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if cfg.DNSStaticRefreshParentDomains.IsUnknown() || cfg.Address.IsUnknown() || cfg.CACertFile.IsUnknown() || cfg.EphemeralAccess.IsUnknown() || cfg.Username.IsUnknown() || cfg.Password.IsUnknown() {
		resp.Diagnostics.AddError("Unknown RouterOS configuration", "API-SSL settings must be known before the provider is configured.")
		return
	}
	domains := map[string]bool{}
	if !cfg.DNSStaticRefreshParentDomains.IsNull() {
		var names []types.String
		resp.Diagnostics.Append(cfg.DNSStaticRefreshParentDomains.ElementsAs(ctx, &names, false)...)
		for _, name := range names {
			if name.IsUnknown() || name.IsNull() || strings.TrimSpace(name.ValueString()) != name.ValueString() || dnsDomain(name.ValueString()) == "" {
				resp.Diagnostics.AddError("Invalid DNS refresh domain", "Supply known nonempty DNS parent domain names.")
				continue
			}
			domains[dnsDomain(name.ValueString())] = true
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}
	address := cfg.Address.ValueString()
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" || port == "" {
		resp.Diagnostics.AddError("Invalid RouterOS address", "Use an API-SSL host and port, for example router.example:8729.")
		return
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	if path := cfg.CACertFile.ValueString(); path != "" {
		contents, err := os.ReadFile(path)
		roots, rootsErr := x509.SystemCertPool()
		if err != nil || rootsErr != nil || !roots.AppendCertsFromPEM(contents) {
			resp.Diagnostics.AddError("Invalid RouterOS CA file", "Supply a readable PEM file containing a CA certificate.")
			return
		}
		tlsConfig.RootCAs = roots
	}
	prefix := "ROUTEROS_"
	if cfg.EphemeralAccess.ValueBool() {
		prefix = "ROUTEROS_EPHEMERAL_"
	}
	client := &routerClient{
		address:           address,
		dnsRefreshDomains: domains,
		tlsConfig:         tlsConfig,
		username:          credential(cfg.Username, prefix+"USERNAME"),
		password:          credential(cfg.Password, prefix+"PASSWORD"),
	}
	if client.username == "" || client.password == "" {
		resp.Diagnostics.AddError("Missing RouterOS credentials",
			"Set username and password in the provider configuration, or "+prefix+"USERNAME and "+prefix+"PASSWORD in the provider process environment.")
		return
	}
	if cfg.EphemeralAccess.ValueBool() {
		resp.EphemeralResourceData = client
	} else {
		resp.ResourceData, resp.DataSourceData = client, client
	}
}

// credential prefers the provider argument and falls back to the environment variable.
func credential(value types.String, env string) string {
	if !value.IsNull() && value.ValueString() != "" {
		return value.ValueString()
	}
	return os.Getenv(env)
}

func (*routerProvider) Resources(context.Context) []func() resource.Resource {
	result := make([]func() resource.Resource, 0, len(generatedMenus))
	for _, menu := range generatedMenus {
		if menu.pattern == ownedGroupPattern {
			result = append(result, func() resource.Resource { return &ownedGroup{generatedMenu: menu} })
			continue
		}
		result = append(result, func() resource.Resource { return &generatedObject{generatedMenu: menu} })
	}
	return result
}
func (*routerProvider) DataSources(context.Context) []func() datasource.DataSource {
	result := []func() datasource.DataSource{
		func() datasource.DataSource { return &dynamicLeases{} },
		func() datasource.DataSource { return &deviceMode{} },
		func() datasource.DataSource { return &systemPackage{} },
	}
	for _, l := range generatedLookups {
		result = append(result, func() datasource.DataSource { return &lookupDataSource{generatedLookup: l} })
	}
	return result
}
func (*routerProvider) EphemeralResources(context.Context) []func() ephemeral.EphemeralResource {
	return []func() ephemeral.EphemeralResource{func() ephemeral.EphemeralResource { return &wireguardKey{} }}
}
