// Command generator derives provider resources from the RouterOS command tree.
//
//	generator extract -version 7.25.2 -source URL... -out schema.json dump.json...
//	generator generate -schema schema.json -resources resources.json -out generated_menus.go -docs docs/resources
//
// schema/fetch.nu downloads pinned dumps and runs extract. go generate in
// internal/provider runs generate.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
)

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	if len(os.Args) < 2 {
		fail(fmt.Errorf("usage: generator extract|generate [flags]"))
	}
	flags := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	switch os.Args[1] {
	case "extract":
		version := flags.String("version", "", "RouterOS version of the dumps")
		out := flags.String("out", "", "compact schema to write")
		var sources list
		flags.Var(&sources, "source", "source URL and checksum to record (repeatable)")
		_ = flags.Parse(os.Args[2:])
		schema, err := extract(*version, sources, flags.Args())
		if err != nil {
			fail(err)
		}
		contents, err := json.MarshalIndent(schema, "", "  ")
		if err != nil {
			fail(err)
		}
		fail(os.WriteFile(*out, append(contents, '\n'), 0o644))
	case "generate":
		schemaFile := flags.String("schema", "", "compact schema to read")
		out := flags.String("out", "", "Go file to write")
		docs := flags.String("docs", "", "directory for resource documentation")
		allowlist := flags.String("resources", "", "allowlist of generated resources")
		_ = flags.Parse(os.Args[2:])
		contents, err := os.ReadFile(*schemaFile)
		if err != nil {
			fail(err)
		}
		var schema Schema
		if err := json.Unmarshal(contents, &schema); err != nil {
			fail(err)
		}
		contents, err = os.ReadFile(*allowlist)
		if err != nil {
			fail(err)
		}
		var list struct {
			Resources []Resource `json:"resources"`
		}
		decoder := json.NewDecoder(bytes.NewReader(contents))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&list); err != nil {
			fail(fmt.Errorf("%s: %w", *allowlist, err))
		}
		fail(generate(&schema, list.Resources, *out, *docs))
	default:
		fail(fmt.Errorf("unknown command %q", os.Args[1]))
	}
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "generator:", err)
		os.Exit(1)
	}
}
