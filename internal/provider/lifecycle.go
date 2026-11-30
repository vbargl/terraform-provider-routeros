package provider

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Lifecycle timing. Variables so tests can shorten them.
var (
	lifecyclePollInterval  = 3 * time.Second
	lifecycleReadyTimeout  = 15 * time.Minute
	lifecycleStateTimeout  = 2 * time.Minute
	compareOnlyNormalizers = map[string]bool{"leading-slash": true}
	// canonicalNormalizers give a loose attribute a better spelling than the
	// router's. Other loose values are stored as RouterOS returns them,
	// because RouterOS usually keeps the configured order and units.
	canonicalNormalizers = map[string]bool{"prefix": true, "mac": true, "yes-no": true, "policy-set": true}
)

// lifecycleSpec maps RouterOS status flags to a run state. The first flag that
// is true is the state; rename gives some flags another name.
type lifecycleSpec struct {
	flags          []string
	rename         map[string]string
	ready, running []string
	start, stop    string
}

// state returns the observed state of a row, or unknown.
func (l *lifecycleSpec) state(row map[string]string) string {
	for _, flag := range l.flags {
		if row[flag] == "true" || row[flag] == "yes" {
			if name, ok := l.rename[flag]; ok {
				return name
			}
			return flag
		}
	}
	return "unknown"
}

func (l *lifecycleSpec) isRunning(state string) bool { return slices.Contains(l.running, state) }

// listName is a name usable in a comma-separated reference.
var listName = regexp.MustCompile(`^[^,\s]+$`)

func splitList(value string) []string {
	names := []string{}
	for _, name := range strings.Split(value, ",") {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func sameNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// stringModifiers adds replacement to the modifiers of a field that needs it.
func stringModifiers(f generatedField, modifiers []planmodifier.String) []planmodifier.String {
	if !f.replace {
		return modifiers
	}
	if compareOnlyNormalizers[f.normalizer] {
		description := "If the value changes other than by its RouterOS spelling, Terraform will destroy and recreate the resource."
		return append(modifiers, stringplanmodifier.RequiresReplaceIf(func(_ context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
			resp.RequiresReplace = f.normalize(req.StateValue.ValueString()) != f.normalize(req.PlanValue.ValueString())
		}, description, description))
	}
	return append(modifiers, stringplanmodifier.RequiresReplace())
}

func listAttribute(f generatedField, description string) schema.ListAttribute {
	modifiers := []planmodifier.List{listplanmodifier.UseStateForUnknown()}
	if f.replace {
		modifiers = append(modifiers, listplanmodifier.RequiresReplace())
	}
	return schema.ListAttribute{ElementType: types.StringType, Optional: true, Computed: true, PlanModifiers: modifiers,
		Description: description}
}

func (r *generatedObject) lifecycleSchema(attributes map[string]schema.Attribute) {
	if r.lifecycle == nil {
		return
	}
	attributes["running"] = schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("yes"),
		Description: "yes or no: desired run state. A stopped object that should run is started on the next apply."}
	states := []string{}
	for _, flag := range r.lifecycle.flags {
		if name, ok := r.lifecycle.rename[flag]; ok {
			flag = name
		}
		states = append(states, flag)
	}
	attributes["state"] = schema.StringAttribute{Computed: true,
		Description: "Observed state: " + strings.Join(states, ", ") + " or unknown."}
}

// list returns the names of a list field from a plan, state or config.
func list(ctx context.Context, source objectAttributes, f generatedField, diagnostics *diag.Diagnostics) (types.List, []string) {
	var value types.List
	diagnostics.Append(source.GetAttribute(ctx, path.Root(f.attr), &value)...)
	var names []string
	if !value.IsNull() && !value.IsUnknown() {
		diagnostics.Append(value.ElementsAs(ctx, &names, false)...)
	}
	return value, names
}

// storeList keeps the prior order when the router returns the same names.
func storeList(ctx context.Context, state *tfsdk.State, prior objectAttributes, f generatedField, row map[string]string, diagnostics *diag.Diagnostics) {
	names := splitList(row[f.field])
	value, d := types.ListValueFrom(ctx, types.StringType, names)
	diagnostics.Append(d...)
	if before, wanted := list(ctx, prior, f, diagnostics); !before.IsNull() && !before.IsUnknown() && sameNames(wanted, names) {
		value = before
	}
	diagnostics.Append(state.SetAttribute(ctx, path.Root(f.attr), value)...)
}

func (r *generatedObject) storeLifecycle(ctx context.Context, state *tfsdk.State, row map[string]string, diagnostics *diag.Diagnostics) {
	if r.lifecycle == nil {
		return
	}
	observed := r.lifecycle.state(row)
	running := "no"
	if r.lifecycle.isRunning(observed) {
		running = "yes"
	}
	diagnostics.Append(state.SetAttribute(ctx, path.Root("running"), types.StringValue(running))...)
	diagnostics.Append(state.SetAttribute(ctx, path.Root("state"), types.StringValue(observed))...)
}

// wait polls until done reports true, the object disappears (gone) or the timeout passes.
func (r *generatedObject) wait(ctx context.Context, id string, timeout time.Duration, done func(state string) bool) (string, error) {
	deadline := time.Now().Add(timeout)
	for {
		row, err := r.read(ctx, id, "")
		if err != nil {
			return "", err
		}
		state := "gone"
		if row != nil {
			state = r.lifecycle.state(row)
		}
		if done(state) {
			return state, nil
		}
		if time.Now().After(deadline) {
			return state, fmt.Errorf("%s %s is %s after %s", r.menu, id, state, timeout)
		}
		select {
		case <-ctx.Done():
			return state, ctx.Err()
		case <-time.After(lifecyclePollInterval):
		}
	}
}

// setRunning starts or stops the object and waits for the result.
func (r *generatedObject) setRunning(ctx context.Context, id string, running bool, diagnostics *diag.Diagnostics) {
	command, target := r.lifecycle.stop, "stopped"
	if running {
		command, target = r.lifecycle.start, "running"
	}
	if _, _, err := r.client.run(ctx, r.menu+"/"+command, "=.id="+id); err != nil {
		diagnostics.AddError("Change run state", err.Error())
		return
	}
	if _, err := r.wait(ctx, id, lifecycleStateTimeout, func(state string) bool { return state == target }); err != nil {
		diagnostics.AddError("Change run state", err.Error()+". Check "+r.menu+"/print and the RouterOS log on the router.")
	}
}

// afterAdd waits until a new object is ready and starts it when it should run.
func (r *generatedObject) afterAdd(ctx context.Context, id string, plan tfsdk.Plan, diagnostics *diag.Diagnostics) {
	if _, err := r.wait(ctx, id, lifecycleReadyTimeout, func(state string) bool { return slices.Contains(r.lifecycle.ready, state) }); err != nil {
		diagnostics.AddError("RouterOS object not ready", err.Error()+". It did not finish preparing, for example an image pull or extraction. Check "+r.menu+"/print and the RouterOS log.")
		return
	}
	var running types.String
	diagnostics.Append(plan.GetAttribute(ctx, path.Root("running"), &running)...)
	if running.ValueString() == "yes" {
		r.setRunning(ctx, id, true, diagnostics)
	}
}

// afterSet changes the run state when it differs from the desired one.
func (r *generatedObject) afterSet(ctx context.Context, id string, plan tfsdk.Plan, current map[string]string, diagnostics *diag.Diagnostics) {
	var running types.String
	diagnostics.Append(plan.GetAttribute(ctx, path.Root("running"), &running)...)
	if !diagnostics.HasError() && (running.ValueString() == "yes") != r.lifecycle.isRunning(r.lifecycle.state(current)) {
		r.setRunning(ctx, id, running.ValueString() == "yes", diagnostics)
	}
}

// deleteLifecycle stops the object, removes it and waits until it is gone.
func (r *generatedObject) deleteLifecycle(ctx context.Context, id string, diagnostics *diag.Diagnostics) {
	row, err := r.read(ctx, id, "")
	if err != nil {
		diagnostics.AddError("Delete RouterOS object", err.Error())
		return
	}
	if row == nil {
		return
	}
	if state := r.lifecycle.state(row); state != "stopped" && state != "unknown" {
		if state != "stopping" {
			if _, _, err := r.client.run(ctx, r.menu+"/"+r.lifecycle.stop, "=.id="+row[".id"]); err != nil {
				diagnostics.AddError("Stop RouterOS object", err.Error())
				return
			}
		}
		if _, err := r.wait(ctx, row[".id"], lifecycleStateTimeout, func(state string) bool { return state == "stopped" || state == "gone" }); err != nil {
			diagnostics.AddError("Stop RouterOS object", err.Error())
			return
		}
	}
	if _, _, err := r.client.run(ctx, r.menu+"/remove", "=.id="+row[".id"]); err != nil {
		diagnostics.AddError("Remove RouterOS object", err.Error())
		return
	}
	if _, err := r.wait(ctx, row[".id"], lifecycleStateTimeout, func(state string) bool { return state == "gone" }); err != nil {
		diagnostics.AddError("Remove RouterOS object", err.Error())
	}
}
