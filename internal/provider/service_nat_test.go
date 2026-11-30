package provider

import (
	"maps"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestServiceNATScopesAndOperations(t *testing.T) {
	base := map[string]string{
		"chain": "dstnat", "action": "dst-nat", "in-interface": "ether1",
		"dst-address": "192.0.2.10/32", "protocol": "tcp", "dst-port": "25",
		"to-addresses": "192.168.1.20", "to-ports": "25",
	}
	for _, test := range []struct {
		name   string
		change map[string]string
		valid  bool
	}{
		{"forward", nil, true},
		{"no translation port", map[string]string{"to-ports": ""}, true},
		{"all destinations", map[string]string{"dst-address": "0.0.0.0/0"}, false},
		{"destination subnet", map[string]string{"dst-address": "192.0.2.0/24"}, false},
		{"empty interface", map[string]string{"in-interface": ""}, false},
		{"all protocols", map[string]string{"protocol": "all"}, false},
		{"port list", map[string]string{"dst-port": "25,587"}, false},
		{"port range", map[string]string{"dst-port": "1-65535"}, false},
		{"port zero", map[string]string{"dst-port": "0"}, false},
		{"port overflow", map[string]string{"to-ports": "65536"}, false},
		{"missing target", map[string]string{"to-addresses": ""}, false},
		{"target subnet", map[string]string{"to-addresses": "192.168.1.0/24"}, false},
		{"unscoped masquerade", map[string]string{"chain": "srcnat", "action": "masquerade"}, false},
		{"wrong chain", map[string]string{"chain": "srcnat"}, false},
		{"bypass with translation", map[string]string{"chain": "srcnat", "action": "accept"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			values := maps.Clone(base)
			maps.Copy(values, test.change)
			config := map[string]types.String{}
			for field, value := range values {
				config[field] = types.StringValue(value)
			}
			r := generatedObject{generatedMenu: testDefinition(t, "service_nat_rule")}
			plan := objectPlan(t, &r, config)
			var result resource.ValidateConfigResponse
			r.ValidateConfig(t.Context(), resource.ValidateConfigRequest{Config: tfsdk.Config(plan)}, &result)
			if result.Diagnostics.HasError() == test.valid {
				t.Fatalf("valid=%t: %v", test.valid, result.Diagnostics)
			}
		})
	}
}
