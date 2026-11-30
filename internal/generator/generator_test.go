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
	// Fixed item lists are skipped.
	if !reflect.DeepEqual(paths, []string{"/interface/tunnel", "/ip/dns", "/ip/dns/static", "/user"}) {
		t.Fatalf("unexpected menus: %v", paths)
	}
	if _, err := extract("7.26", nil, []string{"testdata/dump.json"}); err == nil {
		t.Fatal("expected a version mismatch")
	}
	menus, err := selectMenus(schema)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, menu := range menus {
		got[menu.Name] = menu.Attrs
		if menu.Name == "ip_dns_static" && (!menu.Ordered || !menu.Dynamic || !menu.Fields[0].Bool) {
			t.Errorf("static flags lost: %+v", menu)
		}
		if menu.Name == "ip_dns" && (!menu.Singleton || !menu.Fields[0].Duration) {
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
