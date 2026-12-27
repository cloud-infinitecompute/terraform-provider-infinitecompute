package provider

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/cloud-infinitecompute/terraform-provider-infinitecompute/internal/api"
	"github.com/cloud-infinitecompute/terraform-provider-infinitecompute/internal/client"
)

const (
	defaultCreateTimeout = 20 * time.Minute
	defaultDeleteTimeout = 10 * time.Minute
	defaultUpdateTimeout = 45 * time.Minute // parking and resuming can take 20 minutes each

	running, stopped, parked = "running", "stopped", "parked" // power_state

	// Private state key: true from import until the first update. Some launch
	// options (user_data, delete_disk_with_server) can't be read back from the API.
	importedKey = "imported"
)

// infinitecompute_server: POST /servers with the console's launch rules, then
// wait for active. power_state (start, stop, park, resume) and ssh_access change
// in place. The API can't change anything else about a server, so the rest
// replaces it, but only when it really differs: see ModifyPlan.
type serverResource struct{ c *api.Client }

type serverModel struct {
	ID                   types.String   `tfsdk:"id"`
	Name                 types.String   `tfsdk:"name"`
	ServerType           types.String   `tfsdk:"server_type"`
	Image                types.String   `tfsdk:"image"`
	SSHKey               types.String   `tfsdk:"ssh_key"`
	DiskGB               types.Int64    `tfsdk:"disk_gb"`
	UserData             types.String   `tfsdk:"user_data"`
	DeleteDiskWithServer types.Bool     `tfsdk:"delete_disk_with_server"`
	PowerState           types.String   `tfsdk:"power_state"`
	SSHAccess            types.Object   `tfsdk:"ssh_access"`
	Status               types.String   `tfsdk:"status"`
	Site                 types.String   `tfsdk:"site"`
	IP                   types.String   `tfsdk:"ip"`
	ImageID              types.String   `tfsdk:"image_id"`
	Timeouts             timeouts.Value `tfsdk:"timeouts"`
}

var sshAccessTypes = map[string]attr.Type{
	"enabled": types.BoolType,
	"host":    types.StringType,
	"port":    types.Int64Type,
	"user":    types.StringType,
	"command": types.StringType,
}

func newServerResource() resource.Resource { return &serverResource{} }

func (r *serverResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_server"
}

func (r *serverResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	// for what the API may not report yet, such as the site of a server imported while parked
	keepKnown := []planmodifier.String{stringplanmodifier.UseNonNullStateForUnknown()}
	resp.Schema = schema.Schema{
		Description: "A GPU or CPU server. It boots from a new volume on its site's backed-up storage.",
		Attributes: map[string]schema.Attribute{
			"id":          schema.StringAttribute{Computed: true, PlanModifiers: keep},
			"name":        schema.StringAttribute{Required: true, PlanModifiers: replace},
			"server_type": schema.StringAttribute{Required: true, Description: "A server type's name or id; see the infinitecompute_server_type data source."},
			"image":       schema.StringAttribute{Required: true, Description: "An image id (or name) built for the type's GPU; see the infinitecompute_image data source."},
			"ssh_key":     schema.StringAttribute{Required: true, PlanModifiers: replace, Description: "The name of one of your SSH keys."},
			"disk_gb": schema.Int64Attribute{
				Optional: true, Computed: true, PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
				Description: "System disk size in GB. Default 50, or the image's minimum if larger.",
			},
			"user_data": schema.StringAttribute{Optional: true, Description: "cloud-init user data, as text."},
			"delete_disk_with_server": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				Description: "Delete the system disk with the server. Default true.",
			},
			"power_state": schema.StringAttribute{
				Optional: true, Computed: true, PlanModifiers: keep,
				Validators: []validator.String{oneOf{running, stopped, parked}},
				Description: "running, stopped or parked, changed in place. A stopped server keeps its GPU and stays billed; " +
					"parked releases the GPU and stops GPU billing, and keeps the disk. Leave it out to manage the state outside Terraform.",
			},
			"ssh_access": schema.SingleNestedAttribute{
				Optional:    true,
				Description: "SSH access through the platform's SSH gateway. Changing enabled opens or closes it in place.",
				Attributes: map[string]schema.Attribute{
					"enabled": schema.BoolAttribute{Required: true},
					"host":    schema.StringAttribute{Computed: true},
					"port":    schema.Int64Attribute{Computed: true},
					"user":    schema.StringAttribute{Computed: true},
					"command": schema.StringAttribute{Computed: true, Description: "A ready-made ssh command line."},
				},
			},
			"status":   schema.StringAttribute{Computed: true, Description: "building, active, busy, stopped, parked, deleting or error."},
			"site":     schema.StringAttribute{Computed: true, PlanModifiers: keepKnown, Description: "Site id, as a server type reports it."},
			"ip":       schema.StringAttribute{Computed: true, PlanModifiers: keepKnown, Description: "Private IPv4 address."},
			"image_id": schema.StringAttribute{Computed: true, PlanModifiers: keep},
			"timeouts": timeouts.Attributes(ctx, timeouts.Opts{Create: true, Update: true, Delete: true}),
		},
	}
}

func (r *serverResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = clientFrom(req.ProviderData, &resp.Diagnostics)
}

// ModifyPlan decides what replaces the server and plans ssh_access.
func (r *serverResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return // destroy
	}
	var plan, state serverModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if !req.State.Raw.IsNull() {
		imported, d := req.Private.GetKey(ctx, importedKey)
		resp.Diagnostics.Append(d...)
		r.planReplace(ctx, plan, state, string(imported) == "true", resp)
	}
	planSSH(ctx, plan, state, resp)
}

// planReplace requires a new server for each launch option that really changed.
// Two changes don't count: another way to write the same image or server type
// (name or id), and, right after an import, an option the API doesn't report.
func (r *serverResource) planReplace(ctx context.Context, plan, state serverModel, imported bool, resp *resource.ModifyPlanResponse) {
	replace := func(name string) { resp.RequiresReplace.Append(path.Root(name)) }

	if !plan.Image.Equal(state.Image) {
		same, err := r.sameImage(ctx, plan.Image, state.ImageID)
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("image"), "Could not list images", err.Error())
			return
		}
		if !same {
			replace("image")
		}
	}
	if !plan.ServerType.Equal(state.ServerType) {
		same, err := r.sameServerType(ctx, plan.ServerType, state.ServerType)
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("server_type"), "Could not list server types", err.Error())
			return
		}
		if !same {
			replace("server_type")
		}
	}

	unreported := func(name string, unknown bool) {
		if !imported || !unknown {
			replace(name)
			return
		}
		resp.Diagnostics.AddAttributeWarning(path.Root(name), "Taken from the configuration as is",
			"The server was imported and the API doesn't report "+name+", so Terraform records your value without checking "+
				"or changing the server. To rebuild the server with it, use terraform apply -replace.")
	}
	if !plan.UserData.Equal(state.UserData) {
		unreported("user_data", state.UserData.IsNull())
	}
	if !plan.DeleteDiskWithServer.Equal(state.DeleteDiskWithServer) {
		unreported("delete_disk_with_server", true)
	}
	if !plan.DiskGB.IsUnknown() && !plan.DiskGB.Equal(state.DiskGB) {
		unreported("disk_gb", state.DiskGB.IsNull())
	}
}

// sameImage reports whether want (a name or an id) is the image the server was made from.
func (r *serverResource) sameImage(ctx context.Context, want, imageID types.String) (bool, error) {
	if want.IsUnknown() || r.c == nil || imageID.ValueString() == "" {
		return false, nil
	}
	if want.Equal(imageID) {
		return true, nil
	}
	all, err := r.c.Images(ctx)
	return slices.ContainsFunc(all, func(i client.Image) bool {
		return i.Id == imageID.ValueString() && i.Name == want.ValueString()
	}), err
}

// sameServerType reports whether two values (names or ids) mean the same server type.
func (r *serverResource) sameServerType(ctx context.Context, a, b types.String) (bool, error) {
	if a.IsUnknown() || r.c == nil {
		return false, nil
	}
	all, err := r.c.ServerTypes(ctx)
	return slices.ContainsFunc(all, func(t client.ServerType) bool {
		both := []string{t.Id, t.Name}
		return slices.Contains(both, a.ValueString()) && slices.Contains(both, b.ValueString())
	}), err
}

// planSSH keeps ssh_access's computed values while enabled doesn't change,
// and marks them unknown when it does.
func planSSH(ctx context.Context, plan, state serverModel, resp *resource.ModifyPlanResponse) {
	if plan.SSHAccess.IsNull() || plan.SSHAccess.IsUnknown() {
		return
	}
	want := sshEnabled(plan.SSHAccess)
	if !state.SSHAccess.IsNull() && !state.SSHAccess.IsUnknown() && sshEnabled(state.SSHAccess) == want {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("ssh_access"), state.SSHAccess)...)
		return
	}
	if !want {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("ssh_access"), sshObject(false, nil))...)
		return
	}
	unknown, d := types.ObjectValue(sshAccessTypes, map[string]attr.Value{
		"enabled": types.BoolValue(true),
		"host":    types.StringUnknown(),
		"port":    types.Int64Unknown(),
		"user":    types.StringUnknown(),
		"command": types.StringUnknown(),
	})
	resp.Diagnostics.Append(d...)
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("ssh_access"), unknown)...)
}

func sshEnabled(o types.Object) bool {
	if v, ok := o.Attributes()["enabled"].(basetypes.BoolValue); ok {
		return v.ValueBool()
	}
	return false
}

func sshObject(enabled bool, a *client.SshAccess) types.Object {
	host, user, command := types.StringNull(), types.StringNull(), types.StringNull()
	port := types.Int64Null()
	if enabled && a != nil && a.State == "open" {
		host = types.StringValue(deref(a.Host))
		user = types.StringValue(deref(a.User))
		command = types.StringValue(deref(a.Command))
		port = types.Int64Value(int64(deref(a.Port)))
	}
	o, _ := types.ObjectValue(sshAccessTypes, map[string]attr.Value{
		"enabled": types.BoolValue(enabled), "host": host, "port": port, "user": user, "command": command,
	})
	return o
}

// powerOf is the power_state a status means, or "" while the server is between states.
func powerOf(status string) string {
	switch status {
	case "active":
		return running
	case stopped, parked:
		return status
	}
	return ""
}

// powerAction is the next action from one power state towards another. A parked
// server has to run before it can be stopped.
func powerAction(have, want string) string {
	switch {
	case have == parked:
		return "resume"
	case want == running:
		return "start"
	case want == parked:
		return "park"
	}
	return "stop"
}

// setPower takes the server to the wanted power state and waits until it's there.
func (r *serverResource) setPower(ctx context.Context, id, want string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	have := ""
	settle := func(what string, from string) error {
		moved, unchanged := false, 0
		return waitFor(ctx, time.Until(deadline).Round(time.Second), what, func() (bool, error) {
			s, err := r.c.Server(ctx, id)
			if err != nil {
				return false, err
			}
			if s.Status == "error" {
				return false, fmt.Errorf("the server failed: %s", deref(s.ErrorReason))
			}
			have = powerOf(s.Status)
			if have == "" {
				moved = true
				return false, nil
			}
			if have != from {
				return true, nil
			}
			// Back where it started: the action was accepted and then failed.
			if unchanged++; moved || unchanged >= 3 {
				if from == parked {
					return false, fmt.Errorf("the server is still parked: there may be no free GPU of its type; try again later")
				}
				return false, fmt.Errorf("the server went back to %s", from)
			}
			return false, nil
		})
	}
	if err := settle("the server's current action to finish", ""); err != nil {
		return err
	}
	for have != want {
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s; the server is %s", timeout, have)
		}
		action, from := powerAction(have, want), have
		if err := r.c.ServerAction(ctx, id, action); err != nil {
			return fmt.Errorf("%s: %w", action, err)
		}
		if err := settle("the server to "+action, from); err != nil {
			return err
		}
	}
	return nil
}

func privateIP(s *client.Server) types.String {
	for _, a := range deref(s.Addresses) {
		if a.Version == 4 {
			return types.StringValue(a.Ip)
		}
	}
	return types.StringNull()
}

// fillDisk sets disk_gb, when it isn't known, from the server's system disk: its
// only bootable volume. The size is informational, so a failed read leaves it null.
func (r *serverResource) fillDisk(ctx context.Context, m *serverModel, s *client.Server) {
	if !m.DiskGB.IsNull() && !m.DiskGB.IsUnknown() {
		return
	}
	m.DiskGB = types.Int64Null()
	size, disks := 0, 0
	for _, id := range deref(s.VolumeIds) {
		v, err := r.c.Volume(ctx, id)
		if err != nil {
			return
		}
		if deref(v.Bootable) {
			size, disks = v.SizeGb, disks+1
		}
	}
	if disks == 1 {
		m.DiskGB = types.Int64Value(int64(size))
	}
}

// fill copies what the API reports into the model. Inputs the user gave
// (server_type, image, ssh_key) stay as written unless empty (import).
func fill(m *serverModel, s *client.Server) {
	m.ID = types.StringValue(s.Id)
	m.Name = types.StringValue(s.Name)
	m.Status = types.StringValue(s.Status)
	if now := powerOf(s.Status); now != "" {
		m.PowerState = types.StringValue(now)
	} else if m.PowerState.IsUnknown() {
		m.PowerState = types.StringNull()
	}
	if s.Site != nil {
		m.Site = types.StringValue(s.Site.Id)
	} else if m.Site.IsUnknown() { // the API reports no site while parked; the server's disk keeps it where it was
		m.Site = types.StringNull()
	}
	m.IP = privateIP(s)
	m.ImageID = types.StringValue(deref(s.ImageId))
	if m.ServerType.IsNull() {
		m.ServerType = types.StringValue(deref(s.ServerType))
	}
	if m.Image.IsNull() {
		m.Image = types.StringValue(deref(s.ImageId))
	}
	if m.SSHKey.IsNull() {
		m.SSHKey = types.StringValue(deref(s.SshKey))
	}
	if m.DeleteDiskWithServer.IsNull() {
		m.DeleteDiskWithServer = types.BoolValue(true)
	}
}

func (r *serverResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m serverModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, d := m.Timeouts.Create(ctx, defaultCreateTimeout)
	resp.Diagnostics.Append(d...)

	in := client.ServerCreate{
		Name:                 m.Name.ValueString(),
		ServerType:           m.ServerType.ValueString(),
		Image:                m.Image.ValueString(),
		SshKey:               m.SSHKey.ValueString(),
		DeleteDiskWithServer: m.DeleteDiskWithServer.ValueBoolPointer(),
	}
	if !m.DiskGB.IsNull() && !m.DiskGB.IsUnknown() {
		n := int(m.DiskGB.ValueInt64())
		in.DiskGb = &n
	}
	if !m.UserData.IsNull() {
		in.UserData = m.UserData.ValueStringPointer()
	}
	created, err := r.c.CreateServer(ctx, in, uuid.NewString())
	if err != nil {
		resp.Diagnostics.AddError("Could not create the server", err.Error())
		return
	}
	// Saved before waiting: if the wait fails the server is tainted, not lost.
	ssh, power := m.SSHAccess, m.PowerState.ValueString()
	fill(&m, created)
	if m.DiskGB.IsUnknown() {
		m.DiskGB = types.Int64Null()
	}
	m.SSHAccess = ssh
	if !ssh.IsNull() {
		m.SSHAccess = sshObject(false, nil)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)

	var last *client.Server
	err = waitFor(ctx, timeout, "the server to become active", func() (bool, error) {
		s, err := r.c.Server(ctx, created.Id)
		if err != nil {
			return false, err
		}
		last = s
		switch s.Status {
		case "active":
			return true, nil
		case "error":
			return false, fmt.Errorf("the server failed: %s", deref(s.ErrorReason))
		}
		return false, nil
	})
	if last != nil {
		fill(&m, last)
		r.fillDisk(ctx, &m, last)
	}
	if err != nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		resp.Diagnostics.AddError("The server didn't become active", err.Error())
		return
	}
	if !ssh.IsNull() {
		m.SSHAccess = sshObject(false, nil)
		if sshEnabled(ssh) {
			a, err := r.c.OpenSSH(ctx, m.ID.ValueString())
			if err != nil {
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
				resp.Diagnostics.AddError("Could not open SSH access", err.Error())
				return
			}
			m.SSHAccess = sshObject(true, a)
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if power == "" || power == running {
		return
	}
	timeout, d = m.Timeouts.Update(ctx, defaultUpdateTimeout)
	resp.Diagnostics.Append(d...)
	if err := r.setPower(ctx, m.ID.ValueString(), power, timeout); err != nil {
		resp.Diagnostics.AddError("The server was created but isn't "+power, err.Error())
		return
	}
	m.PowerState, m.Status = types.StringValue(power), types.StringValue(power)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *serverResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m serverModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	s, err := r.c.Server(ctx, m.ID.ValueString())
	if api.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Could not read the server", err.Error())
		return
	}
	fill(&m, s)
	r.fillDisk(ctx, &m, s)
	if !m.SSHAccess.IsNull() {
		a, err := r.c.SSHAccess(ctx, s.Id)
		if err != nil {
			resp.Diagnostics.AddError("Could not read SSH access", err.Error())
			return
		}
		m.SSHAccess = sshObject(a.State == "open", a)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *serverResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state serverModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueString()
	timeout, d := plan.Timeouts.Update(ctx, defaultUpdateTimeout)
	resp.Diagnostics.Append(d...)
	power := plan.PowerState.ValueString()
	setPower := func() bool {
		if power == "" || plan.PowerState.Equal(state.PowerState) {
			return true
		}
		if err := r.setPower(ctx, id, power, timeout); err != nil {
			resp.Diagnostics.AddError("The server isn't "+power, err.Error())
			return false
		}
		return true
	}
	// SSH access needs a running server: start before opening it, stop after.
	if power == running && !setPower() {
		return
	}
	want := !plan.SSHAccess.IsNull() && sshEnabled(plan.SSHAccess)
	had := !state.SSHAccess.IsNull() && sshEnabled(state.SSHAccess)
	switch {
	case want && !had:
		a, err := r.c.OpenSSH(ctx, id)
		if err != nil {
			resp.Diagnostics.AddError("Could not open SSH access", err.Error())
			return
		}
		plan.SSHAccess = sshObject(true, a)
	case !want && had:
		if err := r.c.CloseSSH(ctx, id); err != nil && !api.IsNotFound(err) {
			resp.Diagnostics.AddError("Could not close SSH access", err.Error())
			return
		}
		if !plan.SSHAccess.IsNull() {
			plan.SSHAccess = sshObject(false, nil)
		}
	}
	if power != running && !setPower() {
		return
	}
	s, err := r.c.Server(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Could not read the server", err.Error())
		return
	}
	planned := plan.PowerState
	fill(&plan, s)
	if !planned.IsUnknown() {
		plan.PowerState = planned // a change made elsewhere since the plan shows up in the next one
	}
	r.fillDisk(ctx, &plan, s)
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, importedKey, []byte("false"))...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *serverResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m serverModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, d := m.Timeouts.Delete(ctx, defaultDeleteTimeout)
	resp.Diagnostics.Append(d...)
	id := m.ID.ValueString()
	if err := r.c.DeleteServer(ctx, id); err != nil {
		if api.IsNotFound(err) {
			return
		}
		resp.Diagnostics.AddError("Could not delete the server", err.Error())
		return
	}
	err := waitFor(ctx, timeout, "the server to be deleted", func() (bool, error) {
		_, err := r.c.Server(ctx, id)
		if api.IsNotFound(err) {
			return true, nil
		}
		return false, err
	})
	if err != nil {
		resp.Diagnostics.AddError("The server wasn't deleted", err.Error())
	}
}

func (r *serverResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, importedKey, []byte("true"))...)
}
