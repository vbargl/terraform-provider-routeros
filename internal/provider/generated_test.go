package provider

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func generatedResource(t *testing.T, name string, client commandRunner) *generatedObject {
	t.Helper()
	for _, menu := range generatedMenus {
		if menu.name == name {
			return &generatedObject{generatedMenu: menu, client: client}
		}
	}
	t.Fatalf("no generated resource named %s", name)
	return nil
}

// generatedConfig builds a config and plan. Omitted attributes are null in the
// config and unknown in a create plan, or carry state values in an update plan.
func generatedConfig(t *testing.T, r *generatedObject, config map[string]string, state map[string]string) (tfsdk.Config, tfsdk.Plan, tfsdk.State) {
	t.Helper()
	var schema resource.SchemaResponse
	r.Schema(t.Context(), resource.SchemaRequest{}, &schema)
	empty := tftypes.NewValue(schema.Schema.Type().TerraformType(t.Context()), nil)
	cfg := tfsdk.Config{Schema: schema.Schema, Raw: empty}
	plan := tfsdk.Plan{Schema: schema.Schema, Raw: empty}
	prior := tfsdk.State{Schema: schema.Schema, Raw: empty}
	attrs := []string{"id"}
	for _, f := range r.fields {
		attrs = append(attrs, f.attr)
	}
	if r.ordered() {
		attrs = append(attrs, "place_before")
	}
	for _, attr := range attrs {
		configured, inConfig := config[attr]
		stored, inState := state[attr]
		planned := types.StringUnknown()
		switch {
		case inConfig:
			planned = types.StringValue(configured)
		case inState:
			planned = types.StringValue(stored)
		case attr == "place_before":
			planned = types.StringNull()
		}
		value := types.StringNull()
		if inConfig {
			value = types.StringValue(configured)
		}
		stateValue := types.StringNull()
		if inState {
			stateValue = types.StringValue(stored)
		}
		for target, v := range map[*tftypes.Value]types.String{&cfg.Raw: value, &plan.Raw: planned, &prior.Raw: stateValue} {
			s := tfsdk.State{Schema: schema.Schema, Raw: *target}
			if diagnostics := s.SetAttribute(t.Context(), path.Root(attr), v); diagnostics.HasError() {
				t.Fatal(diagnostics)
			}
			*target = s.Raw
		}
	}
	if r.menu == dnsStaticMenu {
		for target, raw := range map[*tftypes.Value]tftypes.Value{&cfg.Raw: cfg.Raw, &plan.Raw: plan.Raw, &prior.Raw: prior.Raw} {
			state := tfsdk.State{Schema: schema.Schema, Raw: raw}
			if diags := state.SetAttribute(t.Context(), path.Root("refresh_parent_ids"), types.SetNull(types.StringType)); diags.HasError() {
				t.Fatal(diags)
			}
			*target = state.Raw
		}
	}
	return cfg, plan, prior
}

func TestGeneratedSchemasAreValidAndNamesUnique(t *testing.T) {
	names := map[string]bool{}
	secret := regexp.MustCompile(`(password|passphrase|secrets?|(^|_)key)$`)
	p := &routerProvider{}
	for _, constructor := range p.Resources(t.Context()) {
		r := constructor()
		var metadata resource.MetadataResponse
		r.Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "routeros"}, &metadata)
		if names[metadata.TypeName] {
			t.Errorf("duplicate resource %s", metadata.TypeName)
		}
		names[metadata.TypeName] = true
		var schema resource.SchemaResponse
		r.Schema(t.Context(), resource.SchemaRequest{}, &schema)
		if diagnostics := schema.Schema.ValidateImplementation(t.Context()); diagnostics.HasError() {
			t.Errorf("%s: %v", metadata.TypeName, diagnostics)
		}
		if _, generated := r.(*generatedObject); !generated {
			continue
		}
		for attr := range schema.Schema.Attributes {
			if secret.MatchString(attr) && attr != "public_key" {
				t.Errorf("%s exposes secret attribute %s", metadata.TypeName, attr)
			}
		}
	}
	for _, name := range []string{"routeros_ip_dns_static", "routeros_ip_firewall_filter", "routeros_system_identity", "routeros_ip_dns", "routeros_nat_rule", "routeros_ip_address"} {
		if !names[name] {
			t.Errorf("missing resource %s", name)
		}
	}
}

func TestGeneratedDNSRecordLifecycle(t *testing.T) {
	var row map[string]string
	var writes [][]string
	r := generatedResource(t, "ip_dns_static", runFunc(func(_ context.Context, words ...string) ([]map[string]string, string, error) {
		switch words[0] {
		case "/ip/dns/static/add":
			writes = append(writes, words)
			// RouterOS omits type for A records and reports booleans as true/false.
			row = map[string]string{".id": "*1", "name": "kanzo.example", "address": "172.23.0.2", "ttl": "5m", "comment": "console:kanzo-dns", "disabled": "false", "match-subdomain": "false", "dynamic": "false"}
			return nil, "*1", nil
		case "/ip/dns/static/set":
			writes = append(writes, words)
			row["ttl"] = "1h"
			return nil, "", nil
		case "/ip/dns/static/print":
			if !slices.Contains(words, "=.proplist=.id,address,address-list,cname,comment,disabled,forward-to,match-subdomain,mx-exchange,mx-preference,name,ns,regexp,srv-port,srv-priority,srv-target,srv-weight,text,ttl,type,dynamic") {
				t.Fatalf("unexpected projection: %v", words)
			}
			if row == nil {
				return nil, "", nil
			}
			return []map[string]string{{".id": "*0"}, row}, "", nil
		}
		return nil, "", errors.New("unexpected command")
	}))
	config := map[string]string{"name": "kanzo.example", "type": "A", "address": "172.23.0.2", "ttl": "5m", "comment": "console:kanzo-dns"}
	cfg, plan, _ := generatedConfig(t, r, config, nil)
	created := resource.CreateResponse{State: tfsdk.State{Schema: plan.Schema, Raw: tftypes.NewValue(plan.Schema.Type().TerraformType(t.Context()), nil)}}
	r.Create(t.Context(), resource.CreateRequest{Config: cfg, Plan: plan}, &created)
	if created.Diagnostics.HasError() {
		t.Fatal(created.Diagnostics)
	}
	if !slices.Equal(writes[0], []string{"/ip/dns/static/add", "=address=172.23.0.2", "=comment=console:kanzo-dns", "=name=kanzo.example", "=ttl=5m", "=type=A"}) {
		t.Fatalf("add sent unexpected words: %v", writes[0])
	}
	for attr, want := range map[string]string{"id": "*1", "type": "A", "disabled": "no", "match_subdomain": "no", "cname": "", "ttl": "5m"} {
		var got types.String
		created.State.GetAttribute(t.Context(), path.Root(attr), &got)
		if got.ValueString() != want || got.IsUnknown() {
			t.Errorf("%s = %v, want %q", attr, got, want)
		}
	}

	// An update sends only the changed managed attribute.
	state := map[string]string{"id": "*1", "name": "kanzo.example", "type": "A", "address": "172.23.0.2", "ttl": "5m", "comment": "console:kanzo-dns", "disabled": "false"}
	config["ttl"], config["disabled"] = "1h", "no"
	cfg, plan, prior := generatedConfig(t, r, config, state)
	updated := resource.UpdateResponse{State: prior}
	r.Update(t.Context(), resource.UpdateRequest{Config: cfg, Plan: plan, State: prior}, &updated)
	if updated.Diagnostics.HasError() {
		t.Fatal(updated.Diagnostics)
	}
	if len(writes) != 2 || !slices.Equal(writes[1], []string{"/ip/dns/static/set", "=.id=*1", "=ttl=1h"}) {
		t.Fatalf("set sent unexpected words: %v", writes)
	}
}

func TestGeneratedSingletonSetsWithoutID(t *testing.T) {
	settings := map[string]string{"allow-remote-requests": "false", "servers": "192.0.2.53", "cache-size": "2048KiB"}
	var writes [][]string
	r := generatedResource(t, "ip_dns", runFunc(func(_ context.Context, words ...string) ([]map[string]string, string, error) {
		switch words[0] {
		case "/ip/dns/print":
			return []map[string]string{settings}, "", nil
		case "/ip/dns/set":
			writes = append(writes, words)
			settings["allow-remote-requests"] = "true"
			return nil, "", nil
		}
		return nil, "", errors.New("unexpected command")
	}))
	cfg, plan, _ := generatedConfig(t, r, map[string]string{"allow_remote_requests": "yes", "servers": "192.0.2.53"}, nil)
	created := resource.CreateResponse{State: tfsdk.State{Schema: plan.Schema, Raw: tftypes.NewValue(plan.Schema.Type().TerraformType(t.Context()), nil)}}
	r.Create(t.Context(), resource.CreateRequest{Config: cfg, Plan: plan}, &created)
	if created.Diagnostics.HasError() {
		t.Fatal(created.Diagnostics)
	}
	if len(writes) != 1 || !slices.Equal(writes[0], []string{"/ip/dns/set", "=allow-remote-requests=yes"}) {
		t.Fatalf("unexpected settings writes: %v", writes)
	}
	var id, cache types.String
	created.State.GetAttribute(t.Context(), path.Root("id"), &id)
	created.State.GetAttribute(t.Context(), path.Root("cache_size"), &cache)
	if id.ValueString() != "/ip/dns" || cache.ValueString() != "2048KiB" {
		t.Fatalf("unexpected state: %v %v", id, cache)
	}
	deleted := resource.DeleteResponse{}
	r.client = nil
	r.Delete(t.Context(), resource.DeleteRequest{State: created.State}, &deleted)
	if deleted.Diagnostics.HasError() {
		t.Fatal("deleting a singleton must not touch the router")
	}
}

func TestGeneratedReadRejectsDynamicObjects(t *testing.T) {
	r := generatedResource(t, "ip_dns_static", runFunc(func(context.Context, ...string) ([]map[string]string, string, error) {
		return []map[string]string{{".id": "*1", "dynamic": "true"}}, "", nil
	}))
	if _, err := r.read(t.Context(), "*1", ""); err == nil {
		t.Fatal("expected dynamic object rejection")
	}
}

func TestGeneratedOrderedListPlacesAndMoves(t *testing.T) {
	rows := []map[string]string{{".id": "*B"}}
	var writes [][]string
	r := generatedResource(t, "ip_firewall_filter", runFunc(func(_ context.Context, words ...string) ([]map[string]string, string, error) {
		switch words[0] {
		case "/ip/firewall/filter/add":
			writes = append(writes, words)
			// RouterOS ignored the position: the rule lands after its anchor.
			rows = append(rows, map[string]string{".id": "*A", "chain": "forward", "action": "accept"})
			return nil, "*A", nil
		case "/ip/firewall/filter/move":
			writes = append(writes, words)
			rows = []map[string]string{rows[1], rows[0]}
			return nil, "", nil
		case "/ip/firewall/filter/print":
			return rows, "", nil
		}
		return nil, "", errors.New("unexpected command")
	}))
	config := map[string]string{"chain": "forward", "action": "accept", "place_before": "*B"}
	cfg, plan, _ := generatedConfig(t, r, config, nil)
	created := resource.CreateResponse{State: tfsdk.State{Schema: plan.Schema, Raw: tftypes.NewValue(plan.Schema.Type().TerraformType(t.Context()), nil)}}
	r.Create(t.Context(), resource.CreateRequest{Config: cfg, Plan: plan}, &created)
	if created.Diagnostics.HasError() {
		t.Fatal(created.Diagnostics)
	}
	if !slices.Contains(writes[0], "=place-before=*B") {
		t.Fatalf("add did not request the position: %v", writes[0])
	}
	// The refreshed state has no position, so the update moves the rule.
	var anchor types.String
	created.State.GetAttribute(t.Context(), path.Root("place_before"), &anchor)
	if !anchor.IsNull() {
		t.Fatalf("a rule after its anchor was recorded as placed: %v", anchor)
	}
	state := map[string]string{"id": "*A", "chain": "forward", "action": "accept"}
	cfg, plan, prior := generatedConfig(t, r, config, state)
	updated := resource.UpdateResponse{State: prior}
	r.Update(t.Context(), resource.UpdateRequest{Config: cfg, Plan: plan, State: prior}, &updated)
	if updated.Diagnostics.HasError() {
		t.Fatal(updated.Diagnostics)
	}
	if len(writes) != 2 || !slices.Equal(writes[1], []string{"/ip/firewall/filter/move", "=numbers=*A", "=destination=*B"}) {
		t.Fatalf("unexpected writes: %v", writes)
	}
	updated.State.GetAttribute(t.Context(), path.Root("place_before"), &anchor)
	if anchor.ValueString() != "*B" {
		t.Fatalf("position not recorded after move: %v", anchor)
	}
}

func TestGeneratedRulesNameKnownImplementations(t *testing.T) {
	for _, menu := range generatedMenus {
		for _, name := range menu.checks {
			if checks[name] == nil && applyChecks[name] == nil {
				t.Errorf("%s: unknown check %s", menu.name, name)
			}
		}
		for _, f := range menu.fields {
			if _, ok := normalizers[f.normalizer]; f.normalizer != "" && !ok {
				t.Errorf("%s.%s: unknown normalizer %s", menu.name, f.attr, f.normalizer)
			}
			for _, name := range f.validate {
				if validators[name] == nil {
					t.Errorf("%s.%s: unknown validator %s", menu.name, f.attr, name)
				}
			}
			if f.mode != looseField && !menu.strict {
				t.Errorf("%s.%s: field mode does not match the resource", menu.name, f.attr)
			}
		}
	}
}

func TestItemAdoptsByNameAndSkipsDynamicDuplicates(t *testing.T) {
	rows := []map[string]string{
		{".id": "*6", "name": "www-ssl", "port": "443", "disabled": "true", "dynamic": "false"},
		{".id": "*E", "name": "www-ssl", "port": "443", "dynamic": "true"},
	}
	var writes [][]string
	r := generatedResource(t, "ip_service", runFunc(func(_ context.Context, words ...string) ([]map[string]string, string, error) {
		switch words[0] {
		case "/ip/service/print":
			if words[2] != "?name=www-ssl" {
				t.Fatalf("unexpected lookup: %v", words)
			}
			return []map[string]string{maps.Clone(rows[0]), rows[1]}, "", nil
		case "/ip/service/set":
			writes = append(writes, words)
			rows[0]["port"], rows[0]["disabled"] = "8443", "false"
			return nil, "", nil
		}
		return nil, "", errors.New("unexpected command " + words[0])
	}))
	cfg, plan, _ := generatedConfig(t, r, map[string]string{"name": "www-ssl", "port": "8443", "disabled": "no"}, nil)
	created := resource.CreateResponse{State: tfsdk.State{Schema: plan.Schema, Raw: tftypes.NewValue(plan.Schema.Type().TerraformType(t.Context()), nil)}}
	r.Create(t.Context(), resource.CreateRequest{Config: cfg, Plan: plan}, &created)
	if created.Diagnostics.HasError() {
		t.Fatal(created.Diagnostics)
	}
	if len(writes) != 1 || !slices.Equal(writes[0], []string{"/ip/service/set", "=.id=*6", "=port=8443", "=disabled=no"}) {
		t.Fatalf("unexpected writes: %v", writes)
	}
	var id types.String
	created.State.GetAttribute(t.Context(), path.Root("id"), &id)
	if id.ValueString() != "www-ssl" {
		t.Fatalf("id = %v", id)
	}
	deleted := resource.DeleteResponse{}
	r.Delete(t.Context(), resource.DeleteRequest{State: created.State}, &deleted)
	if deleted.Diagnostics.WarningsCount() != 1 || len(writes) != 1 {
		t.Fatal("destroying an item must only warn")
	}
	missing := generatedResource(t, "ip_service", runFunc(func(context.Context, ...string) ([]map[string]string, string, error) { return nil, "", nil }))
	cfg, plan, _ = generatedConfig(t, missing, map[string]string{"name": "nope"}, nil)
	failed := resource.CreateResponse{State: created.State}
	missing.Create(t.Context(), resource.CreateRequest{Config: cfg, Plan: plan}, &failed)
	if !failed.Diagnostics.HasError() {
		t.Fatal("adopting a missing item must fail")
	}
}

func TestCertificateIsSignedAfterAdd(t *testing.T) {
	var calls [][]string
	row := map[string]string{}
	r := generatedResource(t, "certificate", runFunc(func(_ context.Context, words ...string) ([]map[string]string, string, error) {
		calls = append(calls, words)
		switch words[0] {
		case "/certificate/add":
			row = map[string]string{".id": "*3", "name": "waker", "common-name": "router.example"}
			return nil, "*3", nil
		case "/certificate/sign":
			row["fingerprint"], row["invalid-after"] = "6e66f2", "2027-11-30 00:00:00"
			return nil, "", nil
		case "/certificate/print":
			if strings.Contains(words[1], "private-key") {
				t.Fatal("the private key flag is not part of the projection")
			}
			return []map[string]string{row}, "", nil
		}
		return nil, "", errors.New("unexpected command")
	}))
	cfg, plan, _ := generatedConfig(t, r, map[string]string{"name": "waker", "common_name": "router.example"}, nil)
	created := resource.CreateResponse{State: tfsdk.State{Schema: plan.Schema, Raw: tftypes.NewValue(plan.Schema.Type().TerraformType(t.Context()), nil)}}
	r.Create(t.Context(), resource.CreateRequest{Config: cfg, Plan: plan}, &created)
	if created.Diagnostics.HasError() {
		t.Fatal(created.Diagnostics)
	}
	if len(calls) < 2 || !slices.Equal(calls[1], []string{"/certificate/sign", "=number=*3"}) {
		t.Fatalf("certificate was not signed after add: %v", calls)
	}
	var fingerprint types.String
	created.State.GetAttribute(t.Context(), path.Root("fingerprint"), &fingerprint)
	if fingerprint.ValueString() != "6e66f2" {
		t.Fatalf("fingerprint = %v", fingerprint)
	}
	var result resource.ValidateConfigResponse
	cfg, _, _ = generatedConfig(t, r, map[string]string{"name": "waker", "common_name": "x", "key_usage": "digital-signature,tls-server"}, nil)
	r.ValidateConfig(t.Context(), resource.ValidateConfigRequest{Config: cfg}, &result)
	if !result.Diagnostics.HasError() {
		t.Fatal("a self-signed certificate without key-cert-sign must be rejected")
	}
}

func TestUserGroupComparesGrantedPolicies(t *testing.T) {
	r := generatedResource(t, "user_group", nil)
	if r.normalize("policy", "rest-api,read,write") != r.normalize("policy", "read,write,rest-api,!local,!telnet,!ssh") {
		t.Fatal("negated policies must not count")
	}
	policy, _ := r.field("policy")
	if got := policy.sent("read,rest-api"); !strings.HasPrefix(got, "read,rest-api,!api,") || !strings.Contains(got, ",!write") {
		t.Fatalf("policies that are not granted must be negated: %s", got)
	}
	var result resource.ValidateConfigResponse
	cfg, _, _ := generatedConfig(t, r, map[string]string{"name": "waker", "policy": "read,rest,write"}, nil)
	r.ValidateConfig(t.Context(), resource.ValidateConfigRequest{Config: cfg}, &result)
	if !result.Diagnostics.HasError() {
		t.Fatal("an unknown policy must be rejected")
	}
}

func TestUserPasswordIsRequiredAndWriteOnly(t *testing.T) {
	var schema resource.SchemaResponse
	generatedResource(t, "user", nil).Schema(t.Context(), resource.SchemaRequest{}, &schema)
	password, ok := schema.Schema.Attributes["password_wo"].(rschema.StringAttribute)
	if !ok || !password.Required || !password.WriteOnly || !password.Sensitive {
		t.Fatalf("password_wo must be a required, sensitive write-only attribute: %+v", schema.Schema.Attributes["password_wo"])
	}
}

func TestNATRuleMatchesConnectionMark(t *testing.T) {
	if _, ok := testDefinition(t, "nat_rule").field("connection-mark"); !ok {
		t.Fatal("routeros_nat_rule lacks connection_mark")
	}
}

func TestLookupListsObjectsInRouterOrder(t *testing.T) {
	var lookup generatedLookup
	for _, l := range generatedLookups {
		if l.name == "ip_firewall_filter" {
			lookup = l
		}
	}
	d := &lookupDataSource{generatedLookup: lookup, client: runFunc(func(_ context.Context, words ...string) ([]map[string]string, string, error) {
		if words[0] != "/ip/firewall/filter/print" || !strings.Contains(words[1], "in-interface-list") {
			t.Fatalf("unexpected read: %v", words)
		}
		return []map[string]string{
			{".id": "*2", "chain": "forward", "action": "accept", "comment": "console:deny-unapproved"},
			{".id": "*1", "chain": "input", "action": "drop", "in-interface-list": "!LAN"},
		}, "", nil
	})}
	var schema datasource.SchemaResponse
	d.Schema(t.Context(), datasource.SchemaRequest{}, &schema)
	resp := datasource.ReadResponse{State: tfsdk.State{Schema: schema.Schema, Raw: tftypes.NewValue(schema.Schema.Type().TerraformType(t.Context()), nil)}}
	d.Read(t.Context(), datasource.ReadRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	var items []map[string]string
	resp.State.GetAttribute(t.Context(), path.Root("items"), &items)
	if len(items) != 2 || items[0]["id"] != "*2" || items[1]["in-interface-list"] != "!LAN" {
		t.Fatalf("unexpected items: %v", items)
	}
	if _, present := items[1]["comment"]; present {
		t.Fatal("a property RouterOS left out must be missing from the map")
	}
}

func TestDNSRecordChangesFlushTheCache(t *testing.T) {
	var commands []string
	r := generatedResource(t, "ip_dns_static", runFunc(func(_ context.Context, words ...string) ([]map[string]string, string, error) {
		commands = append(commands, words[0])
		switch words[0] {
		case "/ip/dns/static/add":
			return nil, "*1", nil
		case "/ip/dns/static/print":
			return []map[string]string{{".id": "*1", "name": "kanzo.example", "address": "172.23.0.2"}}, "", nil
		}
		return nil, "", nil
	}))
	cfg, plan, _ := generatedConfig(t, r, map[string]string{"name": "kanzo.example", "address": "172.23.0.2"}, nil)
	created := resource.CreateResponse{State: tfsdk.State{Schema: plan.Schema, Raw: tftypes.NewValue(plan.Schema.Type().TerraformType(t.Context()), nil)}}
	r.Create(t.Context(), resource.CreateRequest{Config: cfg, Plan: plan}, &created)
	deleted := resource.DeleteResponse{}
	r.Delete(t.Context(), resource.DeleteRequest{State: created.State}, &deleted)
	if created.Diagnostics.HasError() || deleted.Diagnostics.HasError() ||
		!slices.Equal(commands, []string{"/ip/dns/static/add", "/ip/dns/static/print", "/ip/dns/cache/flush", "/ip/dns/static/print", "/ip/dns/static/remove", "/ip/dns/cache/flush"}) {
		t.Fatalf("unexpected commands: %v %v %v", commands, created.Diagnostics, deleted.Diagnostics)
	}
}

func TestDNSOrderingLifecycle(t *testing.T) {
	parent := map[string]string{".id": "*B", "name": "example.test", "address": "192.0.2.1", "match-subdomain": "true"}
	child := map[string]string{".id": "*A", "name": "child.example.test", "address": "192.0.2.2", "regexp": "old"}
	rows := []map[string]string{parent}
	var writes [][]string
	r := generatedResource(t, "ip_dns_static", runFunc(func(_ context.Context, words ...string) ([]map[string]string, string, error) {
		switch words[0] {
		case "/ip/dns/static/print":
			return rows, "", nil
		case "/ip/dns/static/add":
			if !slices.Contains(words, "=place-before=*B") {
				t.Fatalf("missing create anchor: %v", words)
			}
			rows = []map[string]string{child, parent}
			writes = append(writes, words)
			return nil, "*A", nil
		case "/ip/dns/static/move":
			if !slices.Equal(words, []string{"/ip/dns/static/move", "=numbers=*A", "=destination=*B"}) {
				t.Fatalf("bad move: %v", words)
			}
			rows = []map[string]string{child, parent}
		case "/ip/dns/static/set":
			if !slices.Contains(words, "=regexp=") {
				t.Fatalf("bad clear: %v", words)
			}
			delete(child, "regexp")
		case "/ip/dns/cache/flush":
		default:
			t.Fatalf("unexpected command: %v", words)
		}
		writes = append(writes, words)
		return nil, "", nil
	}))
	config := map[string]string{"name": "child.example.test", "address": "192.0.2.2", "place_before": "*B"}
	cfg, plan, _ := generatedConfig(t, r, config, nil)
	created := resource.CreateResponse{State: tfsdk.State{Schema: plan.Schema, Raw: tftypes.NewValue(plan.Schema.Type().TerraformType(t.Context()), nil)}}
	r.Create(t.Context(), resource.CreateRequest{Config: cfg, Plan: plan}, &created)
	if created.Diagnostics.HasError() {
		t.Fatal(created.Diagnostics)
	}
	if len(writes) != 2 || writes[1][0] != "/ip/dns/cache/flush" {
		t.Fatalf("create did not flush: %v", writes)
	}
	var anchor types.String
	created.State.GetAttribute(t.Context(), path.Root("place_before"), &anchor)
	if anchor.ValueString() != "*B" {
		t.Fatalf("create position: %v", anchor)
	}
	// An external writer puts the parent first. Refresh must expose drift.
	rows = []map[string]string{parent, child}
	refreshed := resource.ReadResponse{State: created.State}
	r.Read(t.Context(), resource.ReadRequest{State: created.State}, &refreshed)
	if refreshed.Diagnostics.HasError() {
		t.Fatal(refreshed.Diagnostics)
	}
	refreshed.State.GetAttribute(t.Context(), path.Root("place_before"), &anchor)
	if !anchor.IsNull() {
		t.Fatalf("order drift hidden: %v", anchor)
	}
	state := map[string]string{"id": "*A", "name": "child.example.test", "address": "192.0.2.2", "regexp": "old"}
	cfg, plan, prior := generatedConfig(t, r, config, state)
	writes = nil
	updated := resource.UpdateResponse{State: prior}
	r.Update(t.Context(), resource.UpdateRequest{Config: cfg, Plan: plan, State: prior}, &updated)
	if updated.Diagnostics.HasError() {
		t.Fatal(updated.Diagnostics)
	}
	if len(writes) != 2 || writes[0][0] != "/ip/dns/static/move" || writes[1][0] != "/ip/dns/cache/flush" {
		t.Fatalf("order-only update must move then flush without set: %v", writes)
	}
	updated.State.GetAttribute(t.Context(), path.Root("place_before"), &anchor)
	if anchor.ValueString() != "*B" {
		t.Fatalf("move position: %v", anchor)
	}
	// Reapply does not move again or change unmanaged fields.
	writes = nil
	r.Update(t.Context(), resource.UpdateRequest{Config: cfg, Plan: plan, State: updated.State}, &updated)
	if updated.Diagnostics.HasError() {
		t.Fatal(updated.Diagnostics)
	}
	if len(writes) != 1 || writes[0][0] != "/ip/dns/cache/flush" {
		t.Fatalf("reapply writes: %v", writes)
	}
	// Clearing regexp still uses the menu's empty-value set semantics.
	config["regexp"] = ""
	cfg, plan, prior = generatedConfig(t, r, config, state)
	writes = nil
	r.Update(t.Context(), resource.UpdateRequest{Config: cfg, Plan: plan, State: prior}, &updated)
	if updated.Diagnostics.HasError() {
		t.Fatal(updated.Diagnostics)
	}
	if len(writes) != 2 || writes[0][0] != "/ip/dns/static/set" || writes[1][0] != "/ip/dns/cache/flush" {
		t.Fatalf("clear writes: %v", writes)
	}
}
