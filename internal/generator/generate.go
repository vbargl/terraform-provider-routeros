package main

import (
	"bytes"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Resource is an allowlist entry. Only listed menus are generated. Add a menu
// after its fixture passed the CHR suite.
type Resource struct {
	Menu    string `json:"menu"`
	Pattern string `json:"pattern"`
	// Name overrides the resource name derived from the menu path.
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// ID is the fixed state ID of a settings resource. It defaults to the menu path.
	ID string `json:"id,omitempty"`
	// ManualDocs keeps a hand-maintained page in docs/resources.
	ManualDocs bool `json:"manual_docs,omitempty"`
	// Checks name resource-level validation in the provider.
	Checks []string `json:"checks,omitempty"`
	// AfterWrite is an action path that runs after every create, update and
	// delete, for example /ip/dns/cache/flush.
	AfterWrite string `json:"after_write,omitempty"`
	// AfterAdd runs a command on a new object, for example sign.
	AfterAdd *Command `json:"after_add,omitempty"`
	// Lifecycle describes the run state of a lifecycle resource.
	Lifecycle *Lifecycle `json:"lifecycle,omitempty"`
	// Fields limits the resource to these properties with strict semantics.
	// Without Fields every manageable property is an optional attribute.
	Fields []Override `json:"fields,omitempty"`
}

// Command runs a menu command with the object ID as Argument.
type Command struct {
	Command  string `json:"command"`
	Argument string `json:"argument"`
}

// Lifecycle maps RouterOS status flags to a run state and names the commands
// that change it.
type Lifecycle struct {
	// Flags are read-only status properties. The first one that is true is
	// the state; Rename gives some of them another name.
	Flags  []string          `json:"flags"`
	Rename map[string]string `json:"rename,omitempty"`
	// Ready states end the wait after add. Running states count as running.
	Ready   []string `json:"ready"`
	Running []string `json:"running"`
	Start   string   `json:"start"`
	Stop    string   `json:"stop"`
}

// Override describes one strict attribute. A field is required, computed
// (read-only) or optional. An optional field without default defaults to "".
type Override struct {
	Name        string `json:"name"`
	Required    bool   `json:"required,omitempty"`
	Computed    bool   `json:"computed,omitempty"`
	Default     string `json:"default,omitempty"`
	Description string `json:"description,omitempty"`
	// Empty is the value that an empty router value stands for.
	Empty string `json:"empty,omitempty"`
	// Normalize names how router and configured values are compared.
	Normalize string `json:"normalize,omitempty"`
	// Values lists accepted values, or accepted elements of a state set.
	Values   []string `json:"values,omitempty"`
	Validate []string `json:"validate,omitempty"`
	// Present requires a computed value to be non-empty on every read.
	Present bool `json:"present,omitempty"`
	// Loose fields are managed only when configured, as in a resource without Fields.
	Loose bool `json:"loose,omitempty"`
	// WriteOnly fields are sent but never read or stored. They need
	// Attribute; the attribute <Attribute>_version triggers a resend.
	WriteOnly bool `json:"write_only,omitempty"`
	// Attribute overrides the attribute name derived from the property name.
	Attribute string `json:"attribute,omitempty"`
	// Role marks the group and key fields of an owned-group resource. The
	// group field names the owned entries; the key field keys the map
	// attribute that Attribute names.
	Role string `json:"role,omitempty"`
	// Replace requires replacement when the value changes. With a
	// comparison-only normalizer, only a change in meaning replaces.
	Replace bool `json:"replace,omitempty"`
	// List makes a loose field a list of names, sent comma-separated and
	// compared regardless of order.
	List bool `json:"list,omitempty"`
	// NotSecret declares that a property whose name looks like a secret is
	// not one, for example the variable name in /container/envs key.
	NotSecret bool `json:"not_secret,omitempty"`
}

// patterns map an allowlist pattern to its runtime constant and the menu shape it requires.
var patterns = map[string]struct {
	constant string
	fits     func(Menu) bool
}{
	"list":         {"listPattern", func(m Menu) bool { return !m.Singleton && !m.Item }},
	"ordered-list": {"orderedListPattern", func(m Menu) bool { return !m.Singleton && !m.Item && m.Ordered }},
	"settings":     {"settingsPattern", func(m Menu) bool { return m.Singleton }},
	"item":         {"itemPattern", func(m Menu) bool { return m.Item }},
	"lifecycle":    {"lifecyclePattern", func(m Menu) bool { return !m.Singleton && !m.Item }},
	"owned-group": {"ownedGroupPattern", func(m Menu) bool {
		return !m.Singleton && !m.Item && slices.ContainsFunc(m.Fields, func(f Field) bool { return f.Name == "disabled" })
	}},
}

// sensitive matches settings that carry secrets. They are never sent, read or
// stored. Public keys are identities, not secrets.
var sensitive = regexp.MustCompile(`(password|passphrase|secrets?|(^|-)key(-[0-9])?|key-val)$`)

var reserved = map[string]bool{
	"id": true, "place_before": true, "refresh_parent_ids": true, "connection": true, "count": true, "depends_on": true,
	"for_each": true, "lifecycle": true, "provider": true, "provisioner": true,
}

func resourceName(path string) string {
	return strings.NewReplacer("/", "_", "-", "_").Replace(strings.TrimPrefix(path, "/"))
}

func attributeName(field string) string {
	return strings.NewReplacer("-", "_", ".", "_", "/", "_").Replace(field)
}

type generated struct {
	Menu
	Name, Pattern string
	Attrs         []string
	Entry         Resource
	// Overrides holds the strict settings of each field, aligned with Fields.
	Overrides []Override
}

func selectMenus(schema *Schema, resources []Resource) ([]generated, error) {
	menus := map[string]Menu{}
	for _, menu := range schema.Menus {
		menus[menu.Path] = menu
	}
	var result []generated
	names := map[string]bool{}
	for _, entry := range resources {
		if entry.Pattern == "lookup" {
			continue
		}
		if entry.AfterWrite != "" && !slices.Contains(schema.Actions, entry.AfterWrite) {
			return nil, fmt.Errorf("%s: after_write %q is not a recorded action", entry.Menu, entry.AfterWrite)
		}
		menu, found := menus[entry.Menu]
		pattern, known := patterns[entry.Pattern]
		switch {
		case !found:
			return nil, fmt.Errorf("%s: not a list or settings menu in RouterOS %s", entry.Menu, schema.Version)
		case !known:
			return nil, fmt.Errorf("%s: unknown pattern %q", entry.Menu, entry.Pattern)
		case !pattern.fits(menu):
			return nil, fmt.Errorf("%s: menu does not fit pattern %q", entry.Menu, entry.Pattern)
		}
		if entry.ID != "" && entry.Pattern != "settings" {
			return nil, fmt.Errorf("%s: only settings resources have a fixed ID", entry.Menu)
		}
		name := entry.Name
		if name == "" {
			name = resourceName(menu.Path)
		}
		if !regexp.MustCompile(`^[a-z][a-z0-9_]*$`).MatchString(name) || names[name] {
			return nil, fmt.Errorf("%s: invalid or duplicate resource name %q", menu.Path, name)
		}
		names[name] = true
		g := generated{Menu: menu, Name: name, Pattern: pattern.constant, Entry: entry}
		g.Ordered = entry.Pattern == "ordered-list"
		if entry.Pattern == "owned-group" && len(entry.Fields) == 0 {
			return nil, fmt.Errorf("%s: an owned group needs fields", entry.Menu)
		}
		if err := checkLifecycle(menu, entry); err != nil {
			return nil, err
		}
		if c := entry.AfterAdd; c != nil && (c.Argument == "" || !slices.Contains(menu.Commands, c.Command) || entry.Pattern != "list") {
			return nil, fmt.Errorf("%s: after_add needs a list resource and an existing command with an argument", entry.Menu)
		}
		if entry.Pattern == "item" && !slices.ContainsFunc(entry.Fields, func(o Override) bool { return o.Role == "key" }) {
			return nil, fmt.Errorf("%s: an item resource needs a key field", entry.Menu)
		}
		if len(entry.Fields) > 0 {
			if err := strictFields(&g, menu, entry); err != nil {
				return nil, err
			}
			result = append(result, g)
			continue
		}
		g.Fields = nil
		seen := map[string]string{}
		for _, field := range menu.Fields {
			last := field.Name[strings.LastIndex(field.Name, ".")+1:]
			if field.Name == "copy-from" || field.Name == "place-before" || (sensitive.MatchString(last) && last != "public-key") {
				continue
			}
			attr := attributeName(field.Name)
			if reserved[attr] || (attr[0] >= '0' && attr[0] <= '9') {
				attr = "routeros_" + attr
			}
			if !regexp.MustCompile(`^[a-z][a-z0-9_]*$`).MatchString(attr) {
				return nil, fmt.Errorf("%s: unsupported attribute %q", menu.Path, field.Name)
			}
			if other, ok := seen[attr]; ok {
				return nil, fmt.Errorf("%s: %q and %q map to %q", menu.Path, other, field.Name, attr)
			}
			seen[attr] = field.Name
			g.Fields = append(g.Fields, field)
			g.Attrs = append(g.Attrs, attr)
		}
		if len(g.Fields) == 0 {
			return nil, fmt.Errorf("%s: no manageable fields", menu.Path)
		}
		result = append(result, g)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

// checkLifecycle checks that the flags and commands of a lifecycle exist.
func checkLifecycle(menu Menu, entry Resource) error {
	l := entry.Lifecycle
	switch {
	case (l != nil) != (entry.Pattern == "lifecycle"):
		return fmt.Errorf("%s: lifecycle settings belong to the lifecycle pattern", menu.Path)
	case l == nil:
		return nil
	case len(entry.Fields) == 0 || len(l.Flags) == 0 || len(l.Ready) == 0 || len(l.Running) == 0:
		return fmt.Errorf("%s: a lifecycle needs fields, flags, ready and running states", menu.Path)
	case !slices.Contains(menu.Commands, l.Start) || !slices.Contains(menu.Commands, l.Stop):
		return fmt.Errorf("%s: the menu has no %q or %q command", menu.Path, l.Start, l.Stop)
	}
	for _, flag := range l.Flags {
		if !slices.ContainsFunc(menu.ReadOnly, func(f Field) bool { return f.Name == flag }) {
			return fmt.Errorf("%s: %q is not a read-only property", menu.Path, flag)
		}
	}
	return nil
}

// strictFields selects the listed fields and checks them against the schema.
func strictFields(g *generated, menu Menu, entry Resource) error {
	g.Fields = nil
	seen := map[string]bool{}
	for _, override := range entry.Fields {
		pool := menu.Fields
		switch {
		case override.Computed:
			pool = menu.ReadOnly
		case override.Role == "key" && entry.Pattern == "item":
			// An item's name is often read-only, as in /ip/service.
			pool = append(slices.Clone(menu.Fields), menu.ReadOnly...)
		}
		var found *Field
		for index := range pool {
			if pool[index].Name == override.Name {
				found = &pool[index]
			}
		}
		last := override.Name[strings.LastIndex(override.Name, ".")+1:]
		switch {
		case found == nil && override.Computed:
			return fmt.Errorf("%s: %q is not a read-only property", menu.Path, override.Name)
		case found == nil:
			return fmt.Errorf("%s: %q is not a writable and readable property", menu.Path, override.Name)
		case sensitive.MatchString(last) && last != "public-key" && !override.WriteOnly && !override.NotSecret:
			return fmt.Errorf("%s: %q carries a secret", menu.Path, override.Name)
		case override.WriteOnly && (override.Attribute == "" || override.Computed || override.Loose || override.Default != ""),
			override.Loose && (override.Required || override.Computed || override.Default != ""),
			override.List && !override.Loose,
			override.Required && (override.Computed || override.Default != ""),
			override.Computed && (override.Default != "" || override.Empty != "" || len(override.Values) > 0):
			return fmt.Errorf("%s: %q combines incompatible settings", menu.Path, override.Name)
		case seen[override.Name]:
			return fmt.Errorf("%s: %q is listed twice", menu.Path, override.Name)
		}
		ownedRole := entry.Pattern == "owned-group" && (override.Role == "group" || override.Role == "key") && override.Attribute != ""
		itemRole := entry.Pattern == "item" && override.Role == "key"
		if override.Role != "" && !ownedRole && !itemRole {
			return fmt.Errorf("%s: %q has an invalid role", menu.Path, override.Name)
		}
		seen[override.Name] = true
		attr := attributeName(override.Name)
		if override.Attribute != "" {
			attr = override.Attribute
		}
		if reserved[attr] || !regexp.MustCompile(`^[a-z][a-z0-9_]*$`).MatchString(attr) {
			return fmt.Errorf("%s: %q maps to the invalid attribute %q", menu.Path, override.Name, attr)
		}
		field := *found
		if override.Description != "" {
			field.Description = override.Description
		}
		g.Fields = append(g.Fields, field)
		g.Attrs = append(g.Attrs, attr)
		g.Overrides = append(g.Overrides, override)
	}
	if entry.Pattern == "owned-group" {
		roles := map[string]int{}
		for _, o := range entry.Fields {
			roles[o.Role]++
		}
		if roles["group"] != 1 || roles["key"] != 1 || roles[""] == 0 {
			return fmt.Errorf("%s: an owned group needs one group field, one key field and entry fields", menu.Path)
		}
	}
	return nil
}

// lookup is a generated data source that lists the objects of a menu.
type lookup struct {
	Name, Path string
	Fields     []Field
}

// selectLookups returns the readable, non-secret properties of each lookup entry.
func selectLookups(schema *Schema, resources []Resource) ([]lookup, error) {
	menus := map[string]Menu{}
	for _, menu := range schema.Menus {
		menus[menu.Path] = menu
	}
	var result []lookup
	for _, entry := range resources {
		if entry.Pattern != "lookup" {
			continue
		}
		menu, found := menus[entry.Menu]
		if !found || menu.Singleton || len(entry.Fields) > 0 {
			return nil, fmt.Errorf("%s: a lookup needs a list or item menu and takes no fields", entry.Menu)
		}
		l := lookup{Name: entry.Name, Path: menu.Path}
		if l.Name == "" {
			l.Name = resourceName(menu.Path)
		}
		for _, field := range append(slices.Clone(menu.Fields), menu.ReadOnly...) {
			last := field.Name[strings.LastIndex(field.Name, ".")+1:]
			if sensitive.MatchString(last) && last != "public-key" || strings.HasPrefix(field.Name, "\"") {
				continue
			}
			l.Fields = append(l.Fields, field)
		}
		if menu.Dynamic {
			l.Fields = append(l.Fields, Field{Name: "dynamic", Description: "Whether RouterOS created the object."})
		}
		sort.Slice(l.Fields, func(i, j int) bool { return l.Fields[i].Name < l.Fields[j].Name })
		result = append(result, l)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

func generate(schema *Schema, resources []Resource, out, docs string) error {
	menus, err := selectMenus(schema, resources)
	if err != nil {
		return err
	}
	lookups, err := selectLookups(schema, resources)
	if err != nil {
		return err
	}
	var code bytes.Buffer
	fmt.Fprintf(&code, "// Code generated by internal/generator from schema/routeros-%s.json and schema/resources.json. DO NOT EDIT.\n\n", schema.Version)
	fmt.Fprintf(&code, "package provider\n\nconst generatedSchemaVersion = %q\n\nvar generatedMenus = []generatedMenu{\n", schema.Version)
	for _, menu := range menus {
		fmt.Fprintf(&code, "{name: %q, menu: %q, pattern: %s, dynamic: %t, strict: %t, id: %q, description: %q, checks: %#v,\n",
			menu.Name, menu.Path, menu.Pattern, menu.Dynamic, len(menu.Overrides) > 0, menu.Entry.ID, menu.Entry.Description, menu.Entry.Checks)
		if slices.Contains(menu.Commands, "unset") {
			code.WriteString("unset: true,\n")
		}
		if menu.Entry.AfterWrite != "" {
			fmt.Fprintf(&code, "afterWrite: %q,\n", menu.Entry.AfterWrite)
		}
		if c := menu.Entry.AfterAdd; c != nil {
			fmt.Fprintf(&code, "addCommand: &menuCommand{command: %q, argument: %q},\n", c.Command, c.Argument)
		}
		if l := menu.Entry.Lifecycle; l != nil {
			fmt.Fprintf(&code, "lifecycle: &lifecycleSpec{flags: %#v, rename: %#v, ready: %#v, running: %#v, start: %q, stop: %q},\n",
				l.Flags, l.Rename, l.Ready, l.Running, l.Start, l.Stop)
		}
		code.WriteString("fields: []generatedField{\n")
		for index, field := range menu.Fields {
			kind := "textField"
			switch {
			case field.Bool:
				kind = "boolField"
			case field.Duration:
				kind = "durationField"
			}
			fmt.Fprintf(&code, "{attr: %q, field: %q, kind: %s, description: %q", menu.Attrs[index], field.Name, kind, field.Description)
			if len(menu.Overrides) > 0 {
				o := menu.Overrides[index]
				mode := "optionalField"
				switch {
				case o.Role == "group":
					mode = "groupField"
				case o.Role == "key":
					mode = "keyField"
				case o.WriteOnly && o.Required:
					mode = "requiredWriteOnlyField"
				case o.WriteOnly:
					mode = "writeOnlyField"
				case o.Required:
					mode = "requiredField"
				case o.Computed:
					mode = "computedField"
				case o.Loose:
					mode = "looseField"
				}
				fmt.Fprintf(&code, ", mode: %s, defaultValue: %q, empty: %q, normalizer: %q, values: %#v, validate: %#v, present: %t, replace: %t, list: %t",
					mode, o.Default, o.Empty, o.Normalize, o.Values, o.Validate, o.Present, o.Replace, o.List)
			}
			code.WriteString("},\n")
		}
		code.WriteString("}},\n")
	}
	code.WriteString("}\n\nvar generatedLookups = []generatedLookup{\n")
	for _, l := range lookups {
		names := []string{}
		for _, f := range l.Fields {
			names = append(names, f.Name)
		}
		fmt.Fprintf(&code, "{name: %q, menu: %q, fields: %#v},\n", l.Name, l.Path, names)
	}
	code.WriteString("}\n")
	formatted, err := format.Source(code.Bytes())
	if err != nil {
		return err
	}
	if err := os.WriteFile(out, formatted, 0o644); err != nil {
		return err
	}
	if err := writeDocs(schema.Version, menus, docs); err != nil {
		return err
	}
	return writeLookupDocs(lookups, filepath.Join(filepath.Dir(docs), "data-sources"))
}

func writeLookupDocs(lookups []lookup, dir string) error {
	pages, _ := filepath.Glob(filepath.Join(dir, "*.md"))
	for _, page := range pages {
		if contents, err := os.ReadFile(page); err == nil && bytes.Contains(contents, []byte(docMarker)) {
			if err := os.Remove(page); err != nil {
				return err
			}
		}
	}
	for _, l := range lookups {
		var page strings.Builder
		summary := fmt.Sprintf("List the objects of the RouterOS %s menu in router order.", l.Path)
		fmt.Fprintf(&page, "---\npage_title: \"routeros_%s (Data Source)\"\ndescription: %q\n---\n\n%s\n\n# routeros_%s (Data Source)\n\n%s\n\n", l.Name, summary, docMarker, l.Name, summary)
		page.WriteString("`items` is a list of maps, one per object, in the order RouterOS returns them. Each map holds `id` and the properties below under their RouterOS names; a property that RouterOS leaves out at its default is missing from the map. Settings that carry secrets are not read.\n\n")
		page.WriteString("| RouterOS property | Description |\n| --- | --- |\n")
		for _, f := range l.Fields {
			fmt.Fprintf(&page, "| `%s` | %s |\n", f.Name, strings.ReplaceAll(f.Description, "|", "\\|"))
		}
		fmt.Fprintf(&page, "\n## Example\n\n```hcl\ndata \"routeros_%s\" \"all\" {}\n\nlocals {\n  ids = [for item in data.routeros_%s.all.items : item.id if lookup(item, \"comment\", \"\") == \"example\"]\n}\n```\n", l.Name, l.Name)
		if err := os.WriteFile(filepath.Join(dir, l.Name+".md"), []byte(page.String()), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func writeDocs(version string, menus []generated, dir string) error {
	// Remove pages of resources that are no longer generated.
	pages, _ := filepath.Glob(filepath.Join(dir, "*.md"))
	for _, page := range pages {
		contents, err := os.ReadFile(page)
		if err == nil && bytes.Contains(contents, []byte(docMarker)) {
			if err := os.Remove(page); err != nil {
				return err
			}
		}
	}
	for _, menu := range menus {
		if menu.Entry.ManualDocs {
			continue
		}
		if len(menu.Overrides) > 0 {
			if err := writeStrictDoc(menu, dir); err != nil {
				return err
			}
			continue
		}
		var page strings.Builder
		summary := fmt.Sprintf("Manage objects in the RouterOS %s menu.", menu.Path)
		if menu.Singleton {
			summary = fmt.Sprintf("Manage the settings of the RouterOS %s menu.", menu.Path)
		}
		fmt.Fprintf(&page, "---\npage_title: \"routeros_%s (Resource)\"\ndescription: %q\n---\n\n", menu.Name, summary)
		fmt.Fprintf(&page, "%s\n\n# routeros_%s (Resource)\n\n%s\n\n", docMarker, menu.Name, summary)
		fmt.Fprintf(&page, "This resource is generated from the RouterOS %s command tree. ", version)
		if menu.Path == "/ip/dns/static" {
			page.WriteString("RouterOS properties are optional strings; `refresh_parent_ids` is an optional set of IDs. Attributes that you set are managed. ")
		} else {
			page.WriteString("Every attribute is an optional RouterOS string. Attributes that you set are managed. ")
		}
		page.WriteString("Attributes that you omit take the router's value and are not changed. Removing an attribute from the configuration stops managing it and leaves the router value. ")
		page.WriteString("Set an attribute to an empty string to clear it on the router.\n\n")
		if menu.Singleton {
			page.WriteString("The menu has a single settings object. Destroying the resource only removes it from state and leaves the router settings unchanged.\n\n")
		} else {
			if menu.Dynamic {
				page.WriteString("Dynamic objects cannot be managed or imported.\n\n")
			}
			if menu.Ordered {
				page.WriteString("Set `place_before` to the ID of an object that must appear later in the same menu. Omit it to leave the position unmanaged.\n\n")
			}
		}
		if menu.Path == "/ip/dns/static" {
			page.WriteString("RouterOS can retain stale DNS matchers after a move. `place_before` alone does not guarantee resolver precedence. Opt in with `refresh_parent_ids` referencing managed parents or the permission output of `routeros_ip_dns_static_record` with `can_refresh = true`. Observing a data source never writes to the router. Only authorized, enabled static records after this record are refreshed by reasserting their current name or regexp; their other values and disabled state are unchanged. Cache flush still follows the write. Use an anchored regexp child when overriding a match-subdomain parent; plain-name precedence is not guaranteed.\n\n")
		}
		page.WriteString("Settings that carry passwords, keys or other secrets are not part of the resource.\n\n")
		page.WriteString("| Attribute | RouterOS property | Description |\n| --- | --- | --- |\n")
		for index, field := range menu.Fields {
			fmt.Fprintf(&page, "| `%s` | `%s` | %s |\n", menu.Attrs[index], field.Name, strings.ReplaceAll(field.Description, "|", "\\|"))
		}
		if menu.Ordered && !menu.Singleton {
			page.WriteString("| `place_before` | | ID of an object that must appear later in the same menu. |\n")
		}
		if menu.Path == "/ip/dns/static" {
			page.WriteString("| `refresh_parent_ids` | | Optional set of authorized parent IDs to refresh after an ordered write. Requires `place_before`. |\n")
		}
		page.WriteString("| `id` | | RouterOS object ID. Computed. |\n\n## Import\n\n")
		if menu.Singleton {
			fmt.Fprintf(&page, "```sh\nterraform import routeros_%s.example %s\n```\n", menu.Name, menu.Path)
		} else {
			fmt.Fprintf(&page, "```sh\nterraform import routeros_%s.example '*A'\n```\n", menu.Name)
		}
		if err := os.WriteFile(filepath.Join(dir, menu.Name+".md"), []byte(page.String()), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// writeStrictDoc writes a page in the style of the hand-maintained pages.
func writeStrictDoc(menu generated, dir string) error {
	var page strings.Builder
	summary := menu.Entry.Description
	if summary == "" {
		summary = fmt.Sprintf("Manage objects in the RouterOS %s menu.", menu.Path)
	}
	fmt.Fprintf(&page, "---\npage_title: \"routeros_%s (Resource)\"\ndescription: %q\n---\n\n", menu.Name, summary)
	fmt.Fprintf(&page, "%s\n\n# routeros_%s (Resource)\n\n%s\n\nThe resource uses RouterOS string representations.\n\n", docMarker, menu.Name, summary)
	page.WriteString("| Attribute | Use | Description |\n| --- | --- | --- |\n")
	for index, o := range menu.Overrides {
		use := "Optional"
		switch {
		case o.Role == "key":
			use = "Required, selects the item"
		case o.WriteOnly && o.Required:
			use = "Required, write-only"
		case o.WriteOnly:
			use = "Optional, write-only"
		case o.Required:
			use = "Required"
		case o.Computed:
			use = "Computed"
		case o.Default != "":
			use = fmt.Sprintf("Optional, defaults to `%s`", o.Default)
		case o.Loose:
			use = "Optional, unmanaged when omitted"
		}
		if o.Replace {
			use += ", replaces the resource when changed"
		}
		description := strings.ReplaceAll(menu.Fields[index].Description, "|", "\\|")
		fmt.Fprintf(&page, "| `%s` | %s | %s |\n", menu.Attrs[index], use, description)
		if o.WriteOnly {
			fmt.Fprintf(&page, "| `%s_version` | Optional | Change it to send `%s` again. |\n", menu.Attrs[index], menu.Attrs[index])
		}
	}
	if menu.Ordered {
		page.WriteString("| `place_before` | Optional | ID of a rule that must appear later in the same menu. |\n")
	}
	importID := "'*A'"
	if menu.Entry.Pattern == "item" {
		importID = "www-ssl"
	}
	fmt.Fprintf(&page, "| `id` | Computed | |\n\n## Import\n\n```sh\nterraform import routeros_%s.example %s\n```\n", menu.Name, importID)
	return os.WriteFile(filepath.Join(dir, menu.Name+".md"), []byte(page.String()), 0o644)
}

const docMarker = "<!-- Generated by internal/generator. DO NOT EDIT. -->"
