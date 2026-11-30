package main

import (
	"reflect"
	"testing"
)

func TestExtractAndSelect(t *testing.T) {
	schema, err := extract("7.25.2", nil, []string{"testdata/dump.json"})
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{}
	for _, menu := range schema.Menus {
		paths = append(paths, menu.Path)
	}
	if !reflect.DeepEqual(paths, []string{"/interface/ethernet", "/interface/tunnel", "/ip/dns", "/ip/dns/static", "/user"}) {
		t.Fatalf("unexpected menus: %v", paths)
	}
	// Fixed item lists have only set.
	if ethernet := schema.Menus[0]; !ethernet.Item || len(ethernet.Fields) != 0 {
		t.Fatalf("fixed item list: %+v", ethernet)
	}
	if _, err := extract("7.26", nil, []string{"testdata/dump.json"}); err == nil {
		t.Fatal("expected a version mismatch")
	}
	for _, bad := range []Resource{
		{Menu: "/interface/ethernet", Pattern: "list"},
		{Menu: "/ip/dns", Pattern: "list"},
		{Menu: "/interface/tunnel", Pattern: "ordered-list"},
		{Menu: "/user", Pattern: "lifecycle"},
	} {
		if _, err := selectMenus(schema, []Resource{bad}); err == nil {
			t.Errorf("expected %+v to be rejected", bad)
		}
	}
	// /user is in the schema but not in the allowlist.
	menus, err := selectMenus(schema, []Resource{
		{Menu: "/interface/tunnel", Pattern: "list"},
		{Menu: "/ip/dns", Pattern: "settings"},
		{Menu: "/ip/dns/static", Pattern: "ordered-list"},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, menu := range menus {
		got[menu.Name] = menu.Attrs
		if menu.Name == "ip_dns_static" && (menu.Pattern != "orderedListPattern" || !menu.Ordered || !menu.Dynamic || !menu.Fields[0].Bool) {
			t.Errorf("static flags lost: %+v", menu)
		}
		if menu.Name == "ip_dns" && (menu.Pattern != "settingsPattern" || !menu.Fields[0].Duration) {
			t.Errorf("settings flags lost: %+v", menu)
		}
	}
	want := map[string][]string{
		// Secrets are dropped, public keys kept, leading digits prefixed.
		"interface_tunnel": {"routeros_802_1_mode", "name", "public_key"},
		"ip_dns":           {"cache_max_ttl", "servers"},
		// copy-from and place-before are not attributes; write-only settings are not readable.
		"ip_dns_static": {"match_subdomain", "name"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected resources: %v", got)
	}
}

func TestStrictOverrides(t *testing.T) {
	schema, err := extract("7.25.2", nil, []string{"testdata/dump.json"})
	if err != nil {
		t.Fatal(err)
	}
	menus, err := selectMenus(schema, []Resource{{Menu: "/interface/tunnel", Pattern: "list", Name: "tunnel", Fields: []Override{
		{Name: "name", Required: true}, {Name: "running", Computed: true, Present: true},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := menus[0]; got.Name != "tunnel" || !reflect.DeepEqual(got.Attrs, []string{"name", "running"}) || !got.Overrides[1].Computed {
		t.Fatalf("unexpected strict resource: %+v", got)
	}
	for _, fields := range [][]Override{
		{{Name: "missing"}},
		{{Name: "ipsec-secret"}},
		{{Name: "name", Computed: true}},
		{{Name: "name", Required: true, Default: "x"}},
		{{Name: "name"}, {Name: "name"}},
		{{Name: "ipsec-secret", WriteOnly: true}},
		{{Name: "name", Loose: true, Required: true}},
	} {
		if _, err := selectMenus(schema, []Resource{{Menu: "/interface/tunnel", Pattern: "list", Fields: fields}}); err == nil {
			t.Errorf("expected %+v to be rejected", fields)
		}
	}
}

func TestWriteOnlySecretNeedsItsOwnAttribute(t *testing.T) {
	schema, err := extract("7.25.2", nil, []string{"testdata/dump.json"})
	if err != nil {
		t.Fatal(err)
	}
	menus, err := selectMenus(schema, []Resource{{Menu: "/interface/tunnel", Pattern: "list", Fields: []Override{
		{Name: "name", Loose: true}, {Name: "ipsec-secret", WriteOnly: true, Attribute: "ipsec_secret_wo"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(menus[0].Attrs, []string{"name", "ipsec_secret_wo"}) {
		t.Fatalf("unexpected attributes: %v", menus[0].Attrs)
	}
}

func TestOwnedGroupNeedsGroupAndKey(t *testing.T) {
	schema := &Schema{Version: "7.25.2", Menus: []Menu{{Path: "/container/envs", Fields: []Field{{Name: "list"}, {Name: "key"}, {Name: "value"}, {Name: "disabled"}}}}}
	group := Override{Name: "list", Role: "group", Attribute: "name"}
	key := Override{Name: "key", Role: "key", Attribute: "env", NotSecret: true}
	if _, err := selectMenus(schema, []Resource{{Menu: "/container/envs", Pattern: "owned-group", Fields: []Override{group, key, {Name: "value"}}}}); err != nil {
		t.Fatal(err)
	}
	for _, fields := range [][]Override{
		{group, {Name: "value"}},
		{group, key},
		{group, {Name: "key", Role: "key", Attribute: "env"}, {Name: "value"}},
	} {
		if _, err := selectMenus(schema, []Resource{{Menu: "/container/envs", Pattern: "owned-group", Fields: fields}}); err == nil {
			t.Errorf("expected %+v to be rejected", fields)
		}
	}
}

func TestLifecycleNeedsCommandsAndFlags(t *testing.T) {
	schema := &Schema{Version: "7.25.2", Menus: []Menu{{Path: "/container", Fields: []Field{{Name: "name"}},
		ReadOnly: []Field{{Name: "running"}, {Name: "stopped"}}, Commands: []string{"start", "stop"}}}}
	good := Lifecycle{Flags: []string{"running", "stopped"}, Ready: []string{"stopped"}, Running: []string{"running"}, Start: "start", Stop: "stop"}
	fields := []Override{{Name: "name", Required: true, Replace: true}}
	if _, err := selectMenus(schema, []Resource{{Menu: "/container", Pattern: "lifecycle", Lifecycle: &good, Fields: fields}}); err != nil {
		t.Fatal(err)
	}
	missingCommand, missingFlag := good, good
	missingCommand.Start = "launch"
	missingFlag.Flags = []string{"healthy"}
	for _, entry := range []Resource{
		{Menu: "/container", Pattern: "lifecycle", Lifecycle: &missingCommand, Fields: fields},
		{Menu: "/container", Pattern: "lifecycle", Lifecycle: &missingFlag, Fields: fields},
		{Menu: "/container", Pattern: "lifecycle", Fields: fields},
		{Menu: "/container", Pattern: "list", Lifecycle: &good, Fields: fields},
		{Menu: "/container", Pattern: "lifecycle", Lifecycle: &good, Fields: []Override{{Name: "name", List: true}}},
	} {
		if _, err := selectMenus(schema, []Resource{entry}); err == nil {
			t.Errorf("expected %+v to be rejected", entry)
		}
	}
}

func TestItemAndAfterAddRules(t *testing.T) {
	schema := &Schema{Version: "7.25.2", Menus: []Menu{
		{Path: "/ip/service", Item: true, Fields: []Field{{Name: "port"}}, ReadOnly: []Field{{Name: "name"}}},
		{Path: "/certificate", Fields: []Field{{Name: "name"}}, Commands: []string{"sign"}},
	}}
	ok := []Resource{
		{Menu: "/ip/service", Pattern: "item", Fields: []Override{{Name: "name", Role: "key"}, {Name: "port", Loose: true}}},
		{Menu: "/certificate", Pattern: "list", AfterAdd: &Command{Command: "sign", Argument: "number"}, Fields: []Override{{Name: "name", Required: true}}},
	}
	if _, err := selectMenus(schema, ok); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []Resource{
		{Menu: "/ip/service", Pattern: "item", Fields: []Override{{Name: "port", Loose: true}}},
		{Menu: "/ip/service", Pattern: "list", Fields: []Override{{Name: "port", Loose: true}}},
		{Menu: "/certificate", Pattern: "list", AfterAdd: &Command{Command: "sign"}, Fields: []Override{{Name: "name", Required: true}}},
		{Menu: "/certificate", Pattern: "list", AfterAdd: &Command{Command: "renew", Argument: "number"}, Fields: []Override{{Name: "name", Required: true}}},
	} {
		if _, err := selectMenus(schema, []Resource{entry}); err == nil {
			t.Errorf("expected %+v to be rejected", entry)
		}
	}
}

func TestLookupsSkipSecretsAndAfterWriteIsChecked(t *testing.T) {
	schema := &Schema{Version: "7.25.2", Actions: []string{"/ip/dns/cache/flush"}, Menus: []Menu{
		{Path: "/interface/tunnel", Dynamic: true, Fields: []Field{{Name: "name"}, {Name: "ipsec-secret"}}, ReadOnly: []Field{{Name: "running"}, {Name: "\"download failed\""}}},
		{Path: "/ip/dns/static", Fields: []Field{{Name: "name"}}},
	}}
	lookups, err := selectLookups(schema, []Resource{{Menu: "/interface/tunnel", Pattern: "lookup"}})
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, f := range lookups[0].Fields {
		names = append(names, f.Name)
	}
	if !reflect.DeepEqual(names, []string{"dynamic", "name", "running"}) {
		t.Fatalf("unexpected lookup fields: %v", names)
	}
	if _, err := selectMenus(schema, []Resource{{Menu: "/ip/dns/static", Pattern: "list", AfterWrite: "/ip/dns/cache/flush"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := selectMenus(schema, []Resource{{Menu: "/ip/dns/static", Pattern: "list", AfterWrite: "/ip/dns/cache/drop"}}); err == nil {
		t.Fatal("an unknown action must be rejected")
	}
}
