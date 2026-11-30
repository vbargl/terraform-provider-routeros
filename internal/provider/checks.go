package provider

import (
	"context"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
)

var (
	objectID = regexp.MustCompile(`^\*[0-9A-Fa-f]+$`)
	envKey   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// attr maps a RouterOS property name to its attribute path.
func attr(field string) path.Path { return path.Root(strings.ReplaceAll(field, "-", "_")) }

type objectAttributes interface {
	GetAttribute(context.Context, path.Path, any) diag.Diagnostics
}

// normalizers compare router and configured values of strict fields. The
// allowlist names them in "normalize".
var normalizers = map[string]func(string) string{
	"yes-no": func(value string) string {
		switch value {
		case "true", "yes":
			return "yes"
		case "false", "no", "":
			return "no"
		}
		return value
	},
	"mac": func(value string) string {
		if mac, err := net.ParseMAC(value); err == nil {
			return strings.ToUpper(mac.String())
		}
		return value
	},
	"duration": normalizeDuration,
	// RouterOS 7.25 returns some directories with a leading slash.
	"leading-slash": func(value string) string { return strings.TrimPrefix(value, "/") },
	"prefix":        normalizePrefix,
	"trimmed-list": func(value string) string {
		items := strings.Split(value, ",")
		for index, item := range items {
			items[index] = strings.TrimSpace(item)
		}
		return strings.Join(items, ",")
	},
	"prefix-set": func(value string) string {
		items := strings.Split(value, ",")
		for index, item := range items {
			items[index] = normalizePrefix(strings.TrimSpace(item))
		}
		slices.Sort(items)
		return strings.Join(items, ",")
	},
	// RouterOS returns every policy, negating the missing ones with "!".
	"policy-set": func(value string) string {
		var granted []string
		for _, policy := range strings.Split(value, ",") {
			if policy = strings.TrimSpace(policy); policy != "" && !strings.HasPrefix(policy, "!") {
				granted = append(granted, policy)
			}
		}
		slices.Sort(granted)
		return strings.Join(granted, ",")
	},
	// RouterOS returns key usages in its own order.
	"set": func(value string) string {
		items := strings.Split(value, ",")
		slices.Sort(items)
		return strings.Join(items, ",")
	},
	// RouterOS returns connection states in its own order.
	"state-set": func(value string) string {
		negated := strings.HasPrefix(value, "!")
		states := strings.Split(strings.TrimPrefix(value, "!"), ",")
		slices.Sort(states)
		value = strings.Join(states, ",")
		if negated {
			value = "!" + value
		}
		return value
	},
}

func normalizePrefix(value string) string {
	if prefix, err := netip.ParsePrefix(value); err == nil {
		return prefix.Masked().String()
	}
	if addr, err := netip.ParseAddr(value); err == nil {
		return netip.PrefixFrom(addr, addr.BitLen()).String()
	}
	return value
}

var routerDuration = regexp.MustCompile(`^(?:([0-9]{1,8})w\s*)?(?:([0-9]{1,8})d\s*)?(?:(\d{1,8}):(\d{2}):(\d{2})|((?:[0-9]+[hms]\s*)+))?$`)

func normalizeDuration(value string) string {
	if seconds, err := strconv.ParseUint(value, 10, 32); err == nil {
		return (time.Duration(seconds) * time.Second).String()
	}
	if duration, err := time.ParseDuration(value); err == nil {
		return duration.String()
	}
	trimmed := strings.TrimSpace(value)
	if match := routerDuration.FindStringSubmatch(trimmed); match != nil && trimmed != "" {
		var normalized time.Duration
		if match[6] != "" {
			suffix, err := time.ParseDuration(strings.Join(strings.Fields(match[6]), ""))
			if err != nil {
				return value
			}
			normalized = suffix
		}
		for index, unit := range []time.Duration{7 * 24 * time.Hour, 24 * time.Hour, time.Hour, time.Minute, time.Second} {
			number, _ := strconv.ParseUint(match[index+1], 10, 32)
			if number > uint64((time.Duration(1<<63-1)-normalized)/unit) {
				return value
			}
			normalized += time.Duration(number) * unit
		}
		return normalized.String()
	}
	return value
}

// validators check a known, non-empty configured value. The allowlist names
// them in "validate". Each returns the summary and detail of its error.
var validators = map[string]func(string) (bool, string, string){
	"ipv4-prefix": func(value string) (bool, string, string) {
		prefix, err := netip.ParsePrefix(value)
		return err == nil && prefix.Addr().Is4(), "Invalid rule match", "Supply an explicit IPv4 prefix."
	},
	"ipv4-prefix-narrow": func(value string) (bool, string, string) {
		prefix, err := netip.ParsePrefix(value)
		return err == nil && prefix.Addr().Is4() && prefix.Bits() > 0, "Invalid rule match", "Supply an explicit IPv4 prefix narrower than /0."
	},
	"ipv4-host": func(value string) (bool, string, string) {
		prefix, err := netip.ParsePrefix(value)
		return err == nil && prefix.Addr().Is4() && prefix.Bits() == 32, "Invalid service destination", "Specify a single IPv4 host as a /32 prefix."
	},
	// A single decimal port, not a list or range.
	"port": func(value string) (bool, string, string) {
		port, err := strconv.Atoi(value)
		return err == nil && port >= 1 && port <= 65535 && strconv.Itoa(port) == value, "Invalid service port",
			"Specify one decimal port between 1 and 65535, not a range or list."
	},
	"ipv4": func(value string) (bool, string, string) {
		addr, err := netip.ParseAddr(value)
		return err == nil && addr.Is4(), "Invalid IPv4 address", "Supply a single IPv4 address."
	},
	"env-name": func(value string) (bool, string, string) {
		return envKey.MatchString(value), "Invalid environment variable name", "Use letters, digits and underscores, not starting with a digit."
	},
	"absolute-path": func(value string) (bool, string, string) {
		return strings.HasPrefix(value, "/"), "Invalid path", "Use an absolute path."
	},
	// A self-signed certificate must be allowed to sign itself.
	"self-signed-usage": func(value string) (bool, string, string) {
		return slices.Contains(strings.Split(value, ","), "key-cert-sign"), "Invalid key usage",
			"Include key-cert-sign: RouterOS signs the certificate with its own key."
	},
	"prefix-list": func(value string) (bool, string, string) {
		for _, entry := range strings.Split(value, ",") {
			if _, err := netip.ParsePrefix(strings.TrimSpace(entry)); err != nil {
				return false, "Invalid address", "Use one or more comma-separated prefixes, for example 192.168.88.20/24."
			}
		}
		return true, "", ""
	},
}

// checks validate a resource across fields. values holds known configured
// values, unknown the fields whose values are not known yet.
var checks = map[string]func(values map[string]string, unknown map[string]bool, diagnostics *diag.Diagnostics){
	// NAT rules are scoped to a VPN interface in the direction of the chain.
	"nat-scope": func(values map[string]string, unknown map[string]bool, diagnostics *diag.Diagnostics) {
		chain, known := values["chain"]
		if !known || (chain != "srcnat" && chain != "dstnat") {
			return
		}
		interfaceField, action := "out-interface", "src-nat"
		if chain == "dstnat" {
			interfaceField, action = "in-interface", "dst-nat"
		}
		if configured, exists := values["action"]; exists && configured != action && configured != "netmap" {
			diagnostics.AddAttributeError(attr("action"), "NAT action does not match the chain", "Use "+action+" or netmap.")
		}
		if !unknown[interfaceField] && values[interfaceField] == "" {
			diagnostics.AddAttributeError(attr(interfaceField), "Missing VPN scope", "Specify the WireGuard or ZeroTier interface in the direction of the chain.")
		}
	},
	// A container takes its image from exactly one source.
	"image-source": func(values map[string]string, unknown map[string]bool, diagnostics *diag.Diagnostics) {
		if !unknown["remote-image"] && !unknown["file"] && (values["remote-image"] == "") == (values["file"] == "") {
			diagnostics.AddAttributeError(attr("remote-image"), "Image source required", "Set exactly one of remote_image and file.")
		}
	},
	// RouterOS matches and translates ports only for TCP and UDP.
	"ports-need-protocol": func(values map[string]string, unknown map[string]bool, diagnostics *diag.Diagnostics) {
		for _, field := range []string{"src-port", "dst-port", "to-ports"} {
			if values[field] != "" && !unknown["protocol"] && values["protocol"] != "tcp" && values["protocol"] != "udp" {
				diagnostics.AddAttributeError(attr("protocol"), "Invalid rule protocol", "Use tcp or udp when matching or translating ports.")
				return
			}
		}
	},
}

// applyChecks run before a write with the values that will be sent.
var applyChecks = map[string]func(ctx context.Context, client commandRunner, values map[string]string, diagnostics *diag.Diagnostics){
	"nat-scope": func(ctx context.Context, client commandRunner, values map[string]string, diagnostics *diag.Diagnostics) {
		name := values["out-interface"]
		if values["chain"] == "dstnat" {
			name = values["in-interface"]
		}
		if !vpnInterface(ctx, client, name) {
			diagnostics.AddError("VPN scope unavailable", "The selected VPN interface must be a readable WireGuard or ZeroTier interface on this router.")
		}
	},
}

// vpnInterface reports whether name is a WireGuard or ZeroTier interface.
// ZeroTier needs its own package, so a failed ZeroTier query means no match.
func vpnInterface(ctx context.Context, client commandRunner, name string) bool {
	for _, menu := range []string{"/interface/wireguard", "/zerotier/interface"} {
		rows, _, err := client.run(ctx, menu+"/print", "=.proplist=name", "?name="+name)
		if err == nil && len(rows) == 1 && rows[0]["name"] == name {
			return true
		}
	}
	return false
}
