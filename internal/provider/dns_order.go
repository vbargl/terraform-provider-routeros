package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const dnsStaticMenu = "/ip/dns/static"

func dnsDomain(name string) string { return strings.ToLower(strings.TrimSuffix(name, ".")) }

func (r *generatedObject) validateDNSParents(ctx context.Context, config tfsdk.Config, diagnostics *diag.Diagnostics) {
	var parents types.Set
	diagnostics.Append(config.GetAttribute(ctx, path.Root("refresh_parent_ids"), &parents)...)
	if parents.IsNull() || parents.IsUnknown() {
		return
	}
	var ids []types.String
	diagnostics.Append(parents.ElementsAs(ctx, &ids, false)...)
	for _, id := range ids {
		if !id.IsUnknown() && (id.IsNull() || !objectID.MatchString(id.ValueString())) {
			diagnostics.AddAttributeError(path.Root("refresh_parent_ids"), "Invalid DNS parent ID", "Supply RouterOS object IDs of static parent records in the same DNS menu.")
		}
	}
	var anchor types.String
	diagnostics.Append(config.GetAttribute(ctx, path.Root("place_before"), &anchor)...)
	if len(ids) > 0 && anchor.IsNull() {
		diagnostics.AddAttributeError(path.Root("place_before"), "Position required for DNS parent refresh", "Set place_before when authorizing refresh_parent_ids.")
	}
}

// refreshDNSParents repairs RouterOS's stale matcher registration after an
// ordered write. Reassert only explicitly authorized records, in API order.
// This runs under the DNS menu lock, before the existing cache flush hook.
func (r *generatedObject) refreshDNSParents(ctx context.Context, id string, parents types.Set) error {
	ids := map[string]bool{}
	if parents.IsUnknown() {
		return fmt.Errorf("parent IDs must be known before refreshing DNS matchers")
	}
	if !parents.IsNull() {
		var values []types.String
		if diagnostics := parents.ElementsAs(ctx, &values, false); diagnostics.HasError() {
			return fmt.Errorf("parent IDs could not be decoded")
		}
		for _, value := range values {
			if value.IsNull() || value.IsUnknown() || !objectID.MatchString(value.ValueString()) {
				return fmt.Errorf("supply known RouterOS parent IDs")
			}
			ids[strings.ToUpper(value.ValueString())] = true
		}
	}
	if len(ids) == 0 && len(r.dnsRefreshDomains) == 0 {
		return nil
	}
	rows, _, err := r.client.run(ctx, dnsStaticMenu+"/print", "=.proplist=.id,name,regexp,match-subdomain,disabled,dynamic")
	if err != nil {
		return fmt.Errorf("could not read DNS parent matchers: %w", err)
	}
	index := -1
	for i, row := range rows {
		if strings.EqualFold(row[".id"], id) {
			index = i
			break
		}
	}
	if index < 0 {
		return fmt.Errorf("the ordered DNS record disappeared before parent refresh")
	}
	// Validate the entire explicit selection before issuing any parent write.
	for parent := range ids {
		found := false
		for i, row := range rows {
			if !strings.EqualFold(row[".id"], parent) {
				continue
			}
			found = true
			if i == index {
				return fmt.Errorf("DNS parent %s cannot be the ordered record itself", parent)
			}
			if enabledFlag(row["dynamic"]) {
				return fmt.Errorf("dynamic DNS parent %s cannot be refreshed", parent)
			}
		}
		if !found {
			return fmt.Errorf("DNS parent %s does not exist in this menu", parent)
		}
	}
	for i, row := range rows[index:] {
		domainAllowed := r.dnsRefreshDomains[dnsDomain(row["name"])] && enabledFlag(row["match-subdomain"])
		if (i != 0 && !ids[strings.ToUpper(row[".id"])] && !domainAllowed) || enabledFlag(row["disabled"]) || enabledFlag(row["dynamic"]) {
			continue
		}
		field := "name"
		if row["regexp"] != "" {
			field = "regexp"
		}
		if row[field] == "" {
			return fmt.Errorf("DNS parent %s has no name or regexp to refresh", row[".id"])
		}
		if _, _, err := r.client.run(ctx, dnsStaticMenu+"/set", "=.id="+row[".id"], "="+field+"="+row[field]); err != nil {
			return fmt.Errorf("could not refresh DNS parent %s; reapply to retry: %w", row[".id"], err)
		}
	}
	return nil
}

func enabledFlag(value string) bool { return value == "yes" || value == "true" }
