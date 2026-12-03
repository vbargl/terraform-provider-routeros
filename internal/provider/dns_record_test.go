package provider

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func dnsRecordConfig(t *testing.T, model dnsStaticRecordModel) (tfsdk.Config, tfsdk.State) {
	t.Helper()
	var schema datasource.SchemaResponse
	(&dnsStaticRecord{}).Schema(t.Context(), datasource.SchemaRequest{}, &schema)
	model.Properties = types.MapNull(types.StringType)
	model.RefreshParentIDs = types.SetNull(types.StringType)
	state := tfsdk.State{Schema: schema.Schema}
	if diagnostics := state.Set(t.Context(), &model); diagnostics.HasError() {
		t.Fatal(diagnostics)
	}
	return tfsdk.Config(state), tfsdk.State{Schema: schema.Schema}
}

func TestDNSRecordObservationAndRefreshPermission(t *testing.T) {
	for _, tc := range []struct {
		name     string
		selector dnsStaticRecordModel
		query    string
		allowed  bool
	}{
		{"default read only", dnsStaticRecordModel{Name: types.StringValue("example.test")}, "?name=example.test", false},
		{"explicit false", dnsStaticRecordModel{Name: types.StringValue("example.test"), CanRefresh: types.BoolValue(false)}, "?name=example.test", false},
		{"name permission", dnsStaticRecordModel{Name: types.StringValue("example.test"), CanRefresh: types.BoolValue(true)}, "?name=example.test", true},
		{"ID permission", dnsStaticRecordModel{ID: types.StringValue("*b"), CanRefresh: types.BoolValue(true)}, "?.id=*B", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			d := &dnsStaticRecord{client: runFunc(func(_ context.Context, words ...string) ([]map[string]string, string, error) {
				calls++
				if words[0] != dnsStaticMenu+"/print" || !slices.Contains(words, tc.query) {
					t.Fatalf("observation must only print the selected object: %v", words)
				}
				return []map[string]string{
					{".id": "*0", "name": "example.test", "dynamic": "yes"},
					{".id": "*B", "name": "example.test", "match-subdomain": "true", "address": "192.0.2.1", "password": "must-not-be-exported"},
				}, "", nil
			})}
			config, state := dnsRecordConfig(t, tc.selector)
			response := datasource.ReadResponse{State: state}
			d.Read(t.Context(), datasource.ReadRequest{Config: config}, &response)
			if response.Diagnostics.HasError() {
				t.Fatal(response.Diagnostics)
			}
			var model dnsStaticRecordModel
			if diagnostics := response.State.Get(t.Context(), &model); diagnostics.HasError() {
				t.Fatal(diagnostics)
			}
			if calls != 1 || model.Name.ValueString() != "example.test" {
				t.Fatalf("unexpected observation: %+v", model)
			}
			if !model.CanRefresh.Equal(types.BoolValue(tc.allowed)) {
				t.Fatalf("can_refresh default/result: %v", model.CanRefresh)
			}
			want := 0
			if tc.allowed {
				want = 1
			}
			if len(model.RefreshParentIDs.Elements()) != want {
				t.Fatalf("permission output: %v", model.RefreshParentIDs)
			}
			if tc.allowed && !model.RefreshParentIDs.Equal(dnsParentSet(t, "*B")) {
				t.Fatal("wrong record authorized")
			}
			if _, ok := model.Properties.Elements()["password"]; ok {
				t.Fatal("unprojected property exported")
			}
			if model.Properties.Elements()["address"] != types.StringValue("192.0.2.1") {
				t.Fatal("observed properties missing")
			}
			if !tc.selector.ID.IsNull() && !model.ID.Equal(tc.selector.ID) {
				t.Fatal("configured ID spelling not preserved")
			}
		})
	}
}

func TestDNSRecordSelectionFailureNeverWrites(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows []map[string]string
		err  error
	}{
		{"missing", nil, nil},
		{"ambiguous", []map[string]string{{".id": "*1", "name": "test"}, {".id": "*2", "name": "test", "disabled": "true"}}, nil},
		{"dynamic only", []map[string]string{{".id": "*1", "name": "test", "dynamic": "true"}}, nil},
		{"invalid returned ID", []map[string]string{{"name": "test"}}, nil},
		{"API error", nil, errors.New("lab failure")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &dnsStaticRecord{client: runFunc(func(_ context.Context, words ...string) ([]map[string]string, string, error) {
				if words[0] != dnsStaticMenu+"/print" {
					t.Fatalf("data source wrote: %v", words)
				}
				return tc.rows, "", tc.err
			})}
			config, state := dnsRecordConfig(t, dnsStaticRecordModel{Name: types.StringValue("test"), CanRefresh: types.BoolValue(true)})
			response := datasource.ReadResponse{State: state}
			d.Read(t.Context(), datasource.ReadRequest{Config: config}, &response)
			if !response.Diagnostics.HasError() {
				t.Fatal("invalid selection reported success")
			}
		})
	}
}

func TestDNSRecordSelectorValidation(t *testing.T) {
	for _, model := range []dnsStaticRecordModel{
		{}, {Name: types.StringValue("")}, {ID: types.StringValue("invalid")},
		{ID: types.StringValue("*1"), Name: types.StringValue("test")},
	} {
		config, _ := dnsRecordConfig(t, model)
		response := datasource.ValidateConfigResponse{}
		(&dnsStaticRecord{}).ValidateConfig(t.Context(), datasource.ValidateConfigRequest{Config: config}, &response)
		if !response.Diagnostics.HasError() {
			t.Fatalf("invalid selector accepted: %+v", model)
		}
	}
	// An unresolved selector is deferred, not used to perform a router operation.
	config, state := dnsRecordConfig(t, dnsStaticRecordModel{ID: types.StringUnknown(), CanRefresh: types.BoolValue(true)})
	validation := datasource.ValidateConfigResponse{}
	(&dnsStaticRecord{}).ValidateConfig(t.Context(), datasource.ValidateConfigRequest{Config: config}, &validation)
	if validation.Diagnostics.HasError() {
		t.Fatal(validation.Diagnostics)
	}
	response := datasource.ReadResponse{State: state}
	(&dnsStaticRecord{}).Read(t.Context(), datasource.ReadRequest{Config: config}, &response)
	if !response.Diagnostics.HasError() {
		t.Fatal("unknown selector was used")
	}
}

func TestDNSRefreshHasNoProviderAllowlist(t *testing.T) {
	var schema provider.SchemaResponse
	(&routerProvider{}).Schema(t.Context(), provider.SchemaRequest{}, &schema)
	if _, ok := schema.Schema.Attributes["dns_static_refresh_parent_domains"]; ok {
		t.Fatal("provider-wide write permission must not exist")
	}
	names := map[string]bool{}
	for _, constructor := range (&routerProvider{}).DataSources(t.Context()) {
		var metadata datasource.MetadataResponse
		constructor().Metadata(t.Context(), datasource.MetadataRequest{ProviderTypeName: "routeros"}, &metadata)
		if names[metadata.TypeName] {
			t.Fatalf("duplicate data source %s", metadata.TypeName)
		}
		names[metadata.TypeName] = true
	}
	if !names["routeros_ip_dns_static_record"] {
		t.Fatal("single-record observation not registered")
	}
}
