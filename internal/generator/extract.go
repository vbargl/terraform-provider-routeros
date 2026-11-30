package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
)

// Schema is the compact, committed form of the RouterOS command tree. It keeps
// only the menus and properties that a generated resource can manage.
type Schema struct {
	Version string   `json:"version"`
	Sources []string `json:"sources"`
	Menus   []Menu   `json:"menus"`
	// Actions are command paths outside menus, such as /ip/dns/cache/flush.
	Actions []string `json:"actions,omitempty"`
}

type Menu struct {
	Path      string `json:"path"`
	Singleton bool   `json:"singleton,omitempty"`
	// Item menus hold a fixed set of objects that can be set but not added,
	// for example /ip/service.
	Item    bool    `json:"item,omitempty"`
	Ordered bool    `json:"ordered,omitempty"`
	Dynamic bool    `json:"dynamic,omitempty"`
	Fields  []Field `json:"fields"`
	// ReadOnly properties can be read but not set, for example public-key.
	ReadOnly []Field `json:"readonly,omitempty"`
	// Commands of the menu besides add, set, remove, print and the common ones.
	Commands []string `json:"commands,omitempty"`
}

type Field struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Bool        bool   `json:"bool,omitempty"`
	Duration    bool   `json:"duration,omitempty"`
}

type node = map[string]json.RawMessage

func decode(raw json.RawMessage) node {
	var n node
	if json.Unmarshal(raw, &n) != nil {
		return nil
	}
	return n
}

func nodeType(n node) string {
	var t string
	_ = json.Unmarshal(n["_type"], &t)
	return t
}

type completion struct {
	Style string `json:"style"`
	Desc  string `json:"desc"`
}

// completions returns the value completions of an argument, without syntax hints.
func completions(arg node) map[string]completion {
	var all map[string]completion
	_ = json.Unmarshal(arg["_completion"], &all)
	for key, value := range all {
		if value.Style == "syntax-meta" {
			delete(all, key)
		}
	}
	return all
}

func description(arg node) string {
	var d string
	_ = json.Unmarshal(arg["desc"], &d)
	return d
}

// extract reads restraml deep-inspect dumps (RouterOS /console/inspect output)
// and writes their union in the compact form.
func extract(version string, sources []string, files []string) (*Schema, error) {
	menus := map[string]*Menu{}
	actions := map[string]bool{}
	for _, file := range files {
		contents, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		var root node
		if err := json.Unmarshal(contents, &root); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		var meta struct {
			Version string `json:"version"`
		}
		_ = json.Unmarshal(root["_meta"], &meta)
		if meta.Version != version {
			return nil, fmt.Errorf("%s describes RouterOS %q, expected %q", file, meta.Version, version)
		}
		delete(root, "_meta")
		walk("", root, menus, actions)
	}
	schema := &Schema{Version: version, Sources: sources}
	for _, menu := range menus {
		sort.Slice(menu.Fields, func(i, j int) bool { return menu.Fields[i].Name < menu.Fields[j].Name })
		// A property that one dump can set is not read-only.
		menu.ReadOnly = slices.DeleteFunc(menu.ReadOnly, func(r Field) bool {
			return slices.ContainsFunc(menu.Fields, func(f Field) bool { return f.Name == r.Name })
		})
		sort.Slice(menu.ReadOnly, func(i, j int) bool { return menu.ReadOnly[i].Name < menu.ReadOnly[j].Name })
		sort.Strings(menu.Commands)
		schema.Menus = append(schema.Menus, *menu)
	}
	sort.Slice(schema.Menus, func(i, j int) bool { return schema.Menus[i].Path < schema.Menus[j].Path })
	for action := range actions {
		schema.Actions = append(schema.Actions, action)
	}
	sort.Strings(schema.Actions)
	return schema, nil
}

// actionDirs are the directories whose commands are recorded as actions, for
// after_write. Add a directory when an entry needs one of its commands;
// recording every command of the tree would triple the schema.
var actionDirs = []string{"/ip/dns/cache"}

func walk(path string, n node, menus map[string]*Menu, actions map[string]bool) {
	keys := make([]string, 0, len(n))
	for key := range n {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if strings.HasPrefix(key, "_") {
			continue
		}
		child := decode(n[key])
		if child == nil {
			continue
		}
		switch nodeType(child) {
		case "dir", "path":
			childPath := path + "/" + key
			if menu := menuOf(childPath, child); menu != nil {
				merge(menus, menu)
			}
			walk(childPath, child, menus, actions)
		case "cmd":
			if slices.Contains(actionDirs, path) {
				actions[path+"/"+key] = true
			}
		}
	}
}

func menuOf(path string, n node) *Menu {
	print, add, set := decode(n["print"]), decode(n["add"]), decode(n["set"])
	if print == nil || set == nil {
		return nil
	}
	menu := &Menu{Path: path}
	common := map[string]bool{"add": true, "set": true, "remove": true, "print": true, "move": true, "edit": true, "export": true,
		"find": true, "get": true, "comment": true, "disable": true, "enable": true, "reset": true}
	for name, raw := range n {
		if child := decode(raw); child != nil && nodeType(child) == "cmd" && !common[name] {
			menu.Commands = append(menu.Commands, name)
		}
	}
	var writable []node
	switch {
	case add != nil && decode(n["remove"]) != nil:
		writable = []node{add, set}
		menu.Ordered = decode(n["move"]) != nil
	case add == nil && set["numbers"] == nil:
		writable = []node{set}
		menu.Singleton = true
	default:
		writable = []node{set}
		menu.Item = true
	}
	// List menus name their readable properties in the proplist completion.
	// Singleton print has no proplist, so every setting is assumed readable.
	readable := completions(decode(print["proplist"]))
	_, menu.Dynamic = readable["dynamic"]
	seen := map[string]bool{}
	for _, args := range writable {
		for name, raw := range args {
			property, isReadable := readable[name]
			isReadable = isReadable || menu.Singleton
			if name == "numbers" {
				continue
			}
			arg := decode(raw)
			if seen[name] || !isReadable || arg == nil || nodeType(arg) != "arg" {
				continue
			}
			seen[name] = true
			field := Field{Name: name, Description: property.Desc}
			if field.Description == "" {
				field.Description = description(arg)
			}
			field.Description = strings.Join(strings.Fields(field.Description), " ")
			values := completions(arg)
			if _, yes := values["yes"]; yes && len(values) == 2 {
				_, field.Bool = values["no"]
			}
			field.Duration = description(arg) == "time interval"
			menu.Fields = append(menu.Fields, field)
		}
	}
	for name, property := range readable {
		if !seen[name] && name != "dynamic" && name != ".id" {
			menu.ReadOnly = append(menu.ReadOnly, Field{Name: name, Description: strings.Join(strings.Fields(property.Desc), " ")})
		}
	}
	return menu
}

func merge(menus map[string]*Menu, menu *Menu) {
	existing, ok := menus[menu.Path]
	if !ok {
		menus[menu.Path] = menu
		return
	}
	existing.Ordered = existing.Ordered || menu.Ordered
	for _, command := range menu.Commands {
		if !slices.Contains(existing.Commands, command) {
			existing.Commands = append(existing.Commands, command)
		}
	}
	existing.Dynamic = existing.Dynamic || menu.Dynamic
	for _, field := range menu.Fields {
		if !slices.ContainsFunc(existing.Fields, func(f Field) bool { return f.Name == field.Name }) {
			existing.Fields = append(existing.Fields, field)
		}
	}
	for _, field := range menu.ReadOnly {
		if !slices.ContainsFunc(existing.ReadOnly, func(f Field) bool { return f.Name == field.Name }) {
			existing.ReadOnly = append(existing.ReadOnly, field)
		}
	}
}
