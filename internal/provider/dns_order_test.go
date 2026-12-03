package provider

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func dnsParentSet(t *testing.T, ids ...string) types.Set {
	t.Helper()
	value, diagnostics := types.SetValueFrom(t.Context(), types.StringType, ids)
	if diagnostics.HasError() {
		t.Fatal(diagnostics)
	}
	return value
}

func TestDNSRefreshPermissionAndScope(t *testing.T) {
	rows := []map[string]string{
		{".id": "*0", "name": "example.test", "match-subdomain": "yes"}, // before child: never touched
		{".id": "*A", "regexp": "^child[.]example[.]test$"},
		{".id": "*B", "name": "Example.TEST.", "match-subdomain": "true", "address": "192.0.2.1"},
		{".id": "*C", "name": "example.test", "match-subdomain": "yes", "disabled": "yes"},
		{".id": "*D", "regexp": "^.*[.]test$"},
		{".id": "*E", "name": "unrelated.test", "match-subdomain": "true"},
		{".id": "*F", "name": "example.test"}, // no match-subdomain: domain permission does not apply
		{".id": "*10", "name": "example.test", "match-subdomain": "yes", "dynamic": "true"},
	}
	var writes [][]string
	r := generatedResource(t, "ip_dns_static", runFunc(func(_ context.Context, words ...string) ([]map[string]string, string, error) {
		if words[0] == dnsStaticMenu+"/print" {
			return rows, "", nil
		}
		writes = append(writes, words)
		return nil, "", nil
	}))
	if err := r.refreshDNSParents(t.Context(), "*A", types.SetNull(types.StringType)); err != nil {
		t.Fatal(err)
	}
	if len(writes) != 0 {
		t.Fatal("default permission wrote another record")
	}
	r.dnsRefreshDomains = map[string]bool{"example.test": true}
	// The set order is irrelevant; API order governs matcher re-registration.
	if err := r.refreshDNSParents(t.Context(), "*A", dnsParentSet(t, "*D", "*B", "*C", "*0")); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{dnsStaticMenu + "/set", "=.id=*A", "=regexp=^child[.]example[.]test$"},
		{dnsStaticMenu + "/set", "=.id=*B", "=name=Example.TEST."},
		{dnsStaticMenu + "/set", "=.id=*D", "=regexp=^.*[.]test$"},
	}
	if !slices.EqualFunc(writes, want, func(a, b []string) bool { return slices.Equal(a, b) }) {
		t.Fatalf("refresh exceeded permission, changed values, or reordered matchers: %v", writes)
	}
}

func TestDNSRefreshRejectsInvalidSelectionBeforeWriting(t *testing.T) {
	for _, id := range []string{"*A", "*FF", "*D"} {
		t.Run(id, func(t *testing.T) {
			r := generatedResource(t, "ip_dns_static", runFunc(func(_ context.Context, words ...string) ([]map[string]string, string, error) {
				if words[0] != dnsStaticMenu+"/print" {
					t.Fatalf("selection was not validated before write: %v", words)
				}
				return []map[string]string{{".id": "*A", "name": "child.test"}, {".id": "*B", "name": "test"}, {".id": "*D", "name": "test", "dynamic": "yes"}}, "", nil
			}))
			if err := r.refreshDNSParents(t.Context(), "*A", dnsParentSet(t, "*B", id)); err == nil {
				t.Fatal("invalid parent accepted")
			}
		})
	}
}

func TestDNSRefreshFailureRetryAndReapply(t *testing.T) {
	child := map[string]string{".id": "*A", "regexp": "^child[.]test$", "address": "192.0.2.2"}
	parent := map[string]string{".id": "*B", "name": "test", "match-subdomain": "true", "address": "192.0.2.1"}
	rows := []map[string]string{parent, child}
	fail := true
	var writes []string
	r := generatedResource(t, "ip_dns_static", runFunc(func(_ context.Context, words ...string) ([]map[string]string, string, error) {
		switch words[0] {
		case dnsStaticMenu + "/print":
			return rows, "", nil
		case dnsStaticMenu + "/move":
			rows = []map[string]string{child, parent}
		case dnsStaticMenu + "/set":
			if slices.Contains(words, "=.id=*B") && fail {
				return nil, "", errors.New("lab failure")
			}
		case "/ip/dns/cache/flush":
		default:
			t.Fatalf("unexpected command %v", words)
		}
		writes = append(writes, words[0])
		return nil, "", nil
	}))
	cfg, plan, prior := generatedConfig(t, r, map[string]string{"place_before": "*B"}, map[string]string{"id": "*A"})
	parents := dnsParentSet(t, "*B")
	configuredParents := tfsdk.State(cfg)
	if diagnostics := configuredParents.SetAttribute(t.Context(), path.Root("refresh_parent_ids"), parents); diagnostics.HasError() {
		t.Fatal(diagnostics)
	}
	cfg.Raw = configuredParents.Raw
	planned := tfsdk.State(plan)
	planned.SetAttribute(t.Context(), path.Root("refresh_parent_ids"), parents)
	plan.Raw = planned.Raw
	updated := resource.UpdateResponse{State: prior}
	r.Update(t.Context(), resource.UpdateRequest{Config: cfg, Plan: plan, State: prior}, &updated)
	if !updated.Diagnostics.HasError() {
		t.Fatal("refresh failure reported success")
	}
	refreshed := resource.ReadResponse{State: updated.State}
	r.Read(t.Context(), resource.ReadRequest{State: updated.State}, &refreshed)
	var anchor types.String
	refreshed.State.GetAttribute(t.Context(), path.Root("place_before"), &anchor)
	if !anchor.IsNull() {
		t.Fatal("physical API position hid failed matcher refresh")
	}
	fail = false
	writes = nil
	retry := resource.UpdateResponse{State: refreshed.State}
	r.Update(t.Context(), resource.UpdateRequest{Config: cfg, Plan: plan, State: refreshed.State}, &retry)
	if retry.Diagnostics.HasError() {
		t.Fatal(retry.Diagnostics)
	}
	if !slices.Equal(writes, []string{dnsStaticMenu + "/set", dnsStaticMenu + "/set", "/ip/dns/cache/flush"}) {
		t.Fatalf("retry did not refresh then flush without moving again: %v", writes)
	}
	writes = nil
	reapplied := resource.UpdateResponse{State: retry.State}
	r.Update(t.Context(), resource.UpdateRequest{Config: cfg, Plan: plan, State: retry.State}, &reapplied)
	if reapplied.Diagnostics.HasError() {
		t.Fatal(reapplied.Diagnostics)
	}
	if !slices.Equal(writes, []string{"/ip/dns/cache/flush"}) {
		t.Fatalf("reapply unexpectedly rewrote parents: %v", writes)
	}
}

func TestDNSRefreshProviderConfiguration(t *testing.T) {
	cfg := providerConfig{Username: types.StringValue("lab"), Password: types.StringValue("not-a-real-password")}
	client, resp := configureCredentials(t, cfg)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if len(client.dnsRefreshDomains) != 0 {
		t.Fatal("DNS parent refresh enabled by default")
	}
	cfg.DNSStaticRefreshParentDomains = dnsParentSet(t, "Example.TEST.")
	client, resp = configureCredentials(t, cfg)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	r := generatedResource(t, "ip_dns_static", nil)
	configured := resource.ConfigureResponse{}
	r.Configure(t.Context(), resource.ConfigureRequest{ProviderData: client}, &configured)
	if !r.dnsRefreshDomains["example.test"] || r.menuLock == nil {
		t.Fatal("permission/lock not propagated to resource")
	}
}

func TestDNSRefreshConfigurationValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		anchor bool
		ids    []string
	}{
		{"missing position", false, []string{"*B"}},
		{"invalid parent ID", true, []string{"not-an-id"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := generatedResource(t, "ip_dns_static", nil)
			config := map[string]string{}
			if tc.anchor {
				config["place_before"] = "*B"
			}
			cfg, _, _ := generatedConfig(t, r, config, nil)
			raw := tfsdk.State(cfg)
			raw.SetAttribute(t.Context(), path.Root("refresh_parent_ids"), dnsParentSet(t, tc.ids...))
			cfg.Raw = raw.Raw
			resp := resource.ValidateConfigResponse{}
			r.ValidateConfig(t.Context(), resource.ValidateConfigRequest{Config: cfg}, &resp)
			if !resp.Diagnostics.HasError() {
				t.Fatal("invalid refresh configuration accepted")
			}
		})
	}
	for _, domain := range []string{"", ".", " trailing.test "} {
		_, resp := configureCredentials(t, providerConfig{Username: types.StringValue("lab"), Password: types.StringValue("not-a-real-password"), DNSStaticRefreshParentDomains: dnsParentSet(t, domain)})
		if !resp.Diagnostics.HasError() {
			t.Fatalf("invalid refresh domain accepted: %q", domain)
		}
	}
}
