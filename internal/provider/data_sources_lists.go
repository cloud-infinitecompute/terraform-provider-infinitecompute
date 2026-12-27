package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cloud-infinitecompute/terraform-provider-infinitecompute/internal/api"
	"github.com/cloud-infinitecompute/terraform-provider-infinitecompute/internal/client"
)

// Data sources that list everything the API key can see, optionally filtered. An
// empty result is an empty list, never an error.

// listDataSource is one such data source: M is its Terraform model.
type listDataSource[M any] struct {
	c      *api.Client
	name   string
	schema schema.Schema
	read   func(ctx context.Context, c *api.Client, m *M) error
}

func (d *listDataSource[M]) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.name
}

func (d *listDataSource[M]) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = d.schema
}

func (d *listDataSource[M]) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *listDataSource[M]) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m M
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := d.read(ctx, d.c, &m); err != nil {
		resp.Diagnostics.AddError("Could not read infinitecompute_"+d.name, err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func text(description string) schema.StringAttribute {
	return schema.StringAttribute{Computed: true, Description: description}
}

func number(description string) schema.Int64Attribute {
	return schema.Int64Attribute{Computed: true, Description: description}
}

func filter(description string) schema.StringAttribute {
	return schema.StringAttribute{Optional: true, Description: description}
}

func texts(description string) schema.ListAttribute {
	return schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: description}
}

func items(description string, attributes map[string]schema.Attribute) schema.ListNestedAttribute {
	return schema.ListNestedAttribute{
		Computed: true, Description: description,
		NestedObject: schema.NestedAttributeObject{Attributes: attributes},
	}
}

// keeps reports whether value passes a filter; an unset filter keeps everything.
func keeps(filter types.String, value string) bool {
	return filter.IsNull() || filter.ValueString() == value
}

func siteOf(s *client.Site) (id, name types.String) {
	if s == nil {
		return types.StringNull(), types.StringNull()
	}
	return types.StringValue(s.Id), types.StringValue(s.Name)
}

func strs(p *[]string) []string {
	if p == nil {
		return []string{}
	}
	return *p
}

func optionalInt(p *int) types.Int64 {
	if p == nil {
		return types.Int64Null()
	}
	return types.Int64Value(int64(*p))
}

// --- infinitecompute_server_types ----------------------------------------------------

type serverTypesModel struct {
	GPUModel    types.String         `tfsdk:"gpu_model"`
	GPUCount    types.Int64          `tfsdk:"gpu_count"`
	Site        types.String         `tfsdk:"site"`
	ServerTypes []serverTypeListItem `tfsdk:"server_types"`
}

type serverTypeListItem struct {
	ID       types.String  `tfsdk:"id"`
	Name     types.String  `tfsdk:"name"`
	GPUModel types.String  `tfsdk:"gpu_model"`
	GPUName  types.String  `tfsdk:"gpu_name"`
	GPUCount types.Int64   `tfsdk:"gpu_count"`
	VRAMGB   types.Int64   `tfsdk:"gpu_memory_gb"`
	VCPUs    types.Int64   `tfsdk:"vcpus"`
	RAMGB    types.Float64 `tfsdk:"ram_gb"`
	Site     types.String  `tfsdk:"site"`
	SiteName types.String  `tfsdk:"site_name"`
	Price    types.String  `tfsdk:"price_per_hour"`
	Currency types.String  `tfsdk:"currency"`
}

func newServerTypesDataSource() datasource.DataSource {
	return &listDataSource[serverTypesModel]{
		name: "server_types",
		schema: schema.Schema{
			Description: "The server types this project can launch, and with them the sites it can use.",
			Attributes: map[string]schema.Attribute{
				"gpu_model": filter(`Only this GPU model id, e.g. h100; "none" for CPU-only types.`),
				"gpu_count": schema.Int64Attribute{Optional: true, Description: "Only types with this many GPUs."},
				"site":      filter("Only this site id."),
				"server_types": items("By name.", map[string]schema.Attribute{
					"id":             text(""),
					"name":           text("Use as server_type on infinitecompute_server."),
					"gpu_model":      text(`GPU model id; "none" for CPU-only types.`),
					"gpu_name":       text("Display name; null for CPU-only types."),
					"gpu_count":      number("GPUs per server; 0 for CPU-only types."),
					"gpu_memory_gb":  number("Memory per GPU."),
					"vcpus":          number(""),
					"ram_gb":         schema.Float64Attribute{Computed: true},
					"site":           text("Site id; use as site on infinitecompute_volume."),
					"site_name":      text("Display name of the site."),
					"price_per_hour": text("Current list price as a decimal string; null when not priced."),
					"currency":       text(""),
				}),
			},
		},
		read: func(ctx context.Context, c *api.Client, m *serverTypesModel) error {
			all, err := c.ServerTypes(ctx)
			if err != nil {
				return err
			}
			m.ServerTypes = []serverTypeListItem{}
			for _, t := range matchServerTypes(all, "", m.GPUModel.ValueString(), m.Site.ValueString(), m.GPUCount) {
				item := serverTypeListItem{
					ID: types.StringValue(t.Id), Name: types.StringValue(t.Name),
					GPUModel: types.StringValue(gpuModelOf(t)), GPUCount: types.Int64Value(gpuCountOf(t)),
					VCPUs: types.Int64Value(int64(t.Vcpus)), RAMGB: types.Float64Value(widen(t.RamGb)),
				}
				item.Site, item.SiteName = siteOf(&t.Site)
				if t.Gpu != nil {
					item.GPUName, item.VRAMGB = types.StringValue(t.Gpu.Name), optionalInt(t.Gpu.VramGb)
				}
				if t.Price != nil {
					item.Price, item.Currency = types.StringValue(t.Price.Amount), types.StringValue(t.Price.Currency)
				}
				m.ServerTypes = append(m.ServerTypes, item)
			}
			return nil
		},
	}
}

// --- infinitecompute_images ----------------------------------------------------------

type imagesModel struct {
	GPUModel types.String    `tfsdk:"gpu_model"`
	Images   []imageListItem `tfsdk:"images"`
}

type imageListItem struct {
	ID         types.String `tfsdk:"id"`
	Name       types.String `tfsdk:"name"`
	GPUModels  []string     `tfsdk:"gpu_models"`
	LoginUser  types.String `tfsdk:"login_user"`
	MinDiskGB  types.Int64  `tfsdk:"min_disk_gb"`
	Visibility types.String `tfsdk:"visibility"`
	CreatedAt  types.String `tfsdk:"created_at"`
}

func newImagesDataSource() datasource.DataSource {
	return &listDataSource[imagesModel]{
		name: "images",
		schema: schema.Schema{
			Description: "The images this project can launch from. Images that aren't ready to use are left out.",
			Attributes: map[string]schema.Attribute{
				"gpu_model": filter(`Only images built for this GPU model id; "none" for CPU-only types.`),
				"images": items("In the API's order.", map[string]schema.Attribute{
					"id":          text("Use as image on infinitecompute_server."),
					"name":        text(""),
					"gpu_models":  texts("The GPU models the image is built for."),
					"login_user":  text("The default SSH user."),
					"min_disk_gb": number("The smallest system disk it fits on."),
					"visibility":  text("public, or project (your project's own)."),
					"created_at":  text("RFC 3339."),
				}),
			},
		},
		read: func(ctx context.Context, c *api.Client, m *imagesModel) error {
			all, err := c.Images(ctx)
			if err != nil {
				return err
			}
			m.Images = []imageListItem{}
			for _, i := range matchImages(all, "", m.GPUModel.ValueString()) {
				m.Images = append(m.Images, imageListItem{
					ID: types.StringValue(i.Id), Name: types.StringValue(i.Name), GPUModels: strs(&i.GpuModels),
					LoginUser: types.StringPointerValue(i.LoginUser), MinDiskGB: optionalInt(i.MinDiskGb),
					Visibility: types.StringValue(i.Visibility), CreatedAt: rfc3339(i.CreatedAt),
				})
			}
			return nil
		},
	}
}

// --- infinitecompute_servers ---------------------------------------------------------

type serversModel struct {
	Name    types.String     `tfsdk:"name"`
	Status  types.String     `tfsdk:"status"`
	Site    types.String     `tfsdk:"site"`
	Servers []serverListItem `tfsdk:"servers"`
}

type serverListItem struct {
	ID         types.String `tfsdk:"id"`
	Name       types.String `tfsdk:"name"`
	Status     types.String `tfsdk:"status"`
	ServerType types.String `tfsdk:"server_type"`
	Site       types.String `tfsdk:"site"`
	SiteName   types.String `tfsdk:"site_name"`
	IP         types.String `tfsdk:"ip"`
	ImageID    types.String `tfsdk:"image_id"`
	SSHKey     types.String `tfsdk:"ssh_key"`
	VolumeIDs  []string     `tfsdk:"volume_ids"`
	CreatedAt  types.String `tfsdk:"created_at"`
}

func newServersDataSource() datasource.DataSource {
	return &listDataSource[serversModel]{
		name: "servers",
		schema: schema.Schema{
			Description: "The project's servers, newest first, whether or not Terraform made them.",
			Attributes: map[string]schema.Attribute{
				"name":   filter("Only servers with this exact name."),
				"status": filter("Only this status, e.g. parked."),
				"site":   filter("Only this site id."),
				"servers": items("Newest first.", map[string]schema.Attribute{
					"id":          text(""),
					"name":        text(""),
					"status":      text("building, active, busy, stopped, parked, deleting or error."),
					"server_type": text(""),
					"site":        text("Site id."),
					"site_name":   text("Display name of the site."),
					"ip":          text("Private IPv4 address."),
					"image_id":    text("The image the system disk came from."),
					"ssh_key":     text("The SSH key it was created with."),
					"volume_ids":  texts("Attached volumes, system disk included."),
					"created_at":  text("RFC 3339."),
				}),
			},
		},
		read: func(ctx context.Context, c *api.Client, m *serversModel) error {
			all, err := c.Servers(ctx)
			if err != nil {
				return err
			}
			m.Servers = []serverListItem{}
			for _, s := range all {
				site, siteName := siteOf(s.Site)
				if !keeps(m.Name, s.Name) || !keeps(m.Status, s.Status) || !keeps(m.Site, site.ValueString()) {
					continue
				}
				m.Servers = append(m.Servers, serverListItem{
					ID: types.StringValue(s.Id), Name: types.StringValue(s.Name), Status: types.StringValue(s.Status),
					ServerType: types.StringPointerValue(s.ServerType), Site: site, SiteName: siteName,
					IP: privateIP(&s), ImageID: types.StringPointerValue(s.ImageId),
					SSHKey: types.StringPointerValue(s.SshKey), VolumeIDs: strs(s.VolumeIds), CreatedAt: rfc3339(s.CreatedAt),
				})
			}
			return nil
		},
	}
}

// --- infinitecompute_volumes ---------------------------------------------------------

type volumesModel struct {
	Name    types.String     `tfsdk:"name"`
	Site    types.String     `tfsdk:"site"`
	Volumes []volumeListItem `tfsdk:"volumes"`
}

type volumeListItem struct {
	ID         types.String `tfsdk:"id"`
	Name       types.String `tfsdk:"name"`
	SizeGB     types.Int64  `tfsdk:"size_gb"`
	Status     types.String `tfsdk:"status"`
	Site       types.String `tfsdk:"site"`
	SiteName   types.String `tfsdk:"site_name"`
	Bootable   types.Bool   `tfsdk:"bootable"`
	AttachedTo []string     `tfsdk:"attached_to"`
	CreatedAt  types.String `tfsdk:"created_at"`
}

func newVolumesDataSource() datasource.DataSource {
	return &listDataSource[volumesModel]{
		name: "volumes",
		schema: schema.Schema{
			Description: "The project's volumes, newest first, servers' system disks included.",
			Attributes: map[string]schema.Attribute{
				"name": filter("Only volumes with this exact name."),
				"site": filter("Only this site id."),
				"volumes": items("Newest first.", map[string]schema.Attribute{
					"id":          text(""),
					"name":        text(""),
					"size_gb":     number(""),
					"status":      text("creating, available, in_use, busy, deleting or error."),
					"site":        text("Site id."),
					"site_name":   text("Display name of the site."),
					"bootable":    schema.BoolAttribute{Computed: true, Description: "True for system disks and copies of them."},
					"attached_to": texts("Server ids."),
					"created_at":  text("RFC 3339."),
				}),
			},
		},
		read: func(ctx context.Context, c *api.Client, m *volumesModel) error {
			all, err := c.Volumes(ctx)
			if err != nil {
				return err
			}
			m.Volumes = []volumeListItem{}
			for _, v := range all {
				site, siteName := siteOf(v.Site)
				if !keeps(m.Name, v.Name) || !keeps(m.Site, site.ValueString()) {
					continue
				}
				m.Volumes = append(m.Volumes, volumeListItem{
					ID: types.StringValue(v.Id), Name: types.StringValue(v.Name), SizeGB: types.Int64Value(int64(v.SizeGb)),
					Status: types.StringValue(v.Status), Site: site, SiteName: siteName,
					Bootable: types.BoolValue(deref(v.Bootable)), AttachedTo: strs(v.AttachedTo), CreatedAt: rfc3339(v.CreatedAt),
				})
			}
			return nil
		},
	}
}

// --- infinitecompute_ssh_keys --------------------------------------------------------

type sshKeysModel struct {
	SSHKeys []sshKeyListItem `tfsdk:"ssh_keys"`
}

type sshKeyListItem struct {
	Name        types.String `tfsdk:"name"`
	Fingerprint types.String `tfsdk:"fingerprint"`
	PublicKey   types.String `tfsdk:"public_key"`
}

func newSSHKeysDataSource() datasource.DataSource {
	return &listDataSource[sshKeysModel]{
		name: "ssh_keys",
		schema: schema.Schema{
			Description: "The SSH public keys of the person who owns the API key (keys belong to a person, not a project).",
			Attributes: map[string]schema.Attribute{
				"ssh_keys": items("By name.", map[string]schema.Attribute{
					"name":        text("Use as ssh_key on infinitecompute_server."),
					"fingerprint": text(""),
					"public_key":  text("OpenSSH format."),
				}),
			},
		},
		read: func(ctx context.Context, c *api.Client, m *sshKeysModel) error {
			all, err := c.SSHKeys(ctx)
			if err != nil {
				return err
			}
			m.SSHKeys = []sshKeyListItem{}
			for _, k := range all {
				m.SSHKeys = append(m.SSHKeys, sshKeyListItem{
					Name: types.StringValue(k.Name), Fingerprint: types.StringValue(k.Fingerprint), PublicKey: types.StringValue(k.PublicKey),
				})
			}
			return nil
		},
	}
}

// --- infinitecompute_usage -----------------------------------------------------------

type usageModel struct {
	Month         types.String      `tfsdk:"month"`
	TotalGPUHours types.Float64     `tfsdk:"total_gpu_hours"`
	Servers       []usageServerItem `tfsdk:"servers"`
	Charges       types.String      `tfsdk:"charges"`
	Currency      types.String      `tfsdk:"currency"`
	RatedUntil    types.String      `tfsdk:"rated_until"`
}

type usageServerItem struct {
	ServerID types.String  `tfsdk:"server_id"`
	Name     types.String  `tfsdk:"name"`
	GPUModel types.String  `tfsdk:"gpu_model"`
	GPUCount types.Int64   `tfsdk:"gpu_count"`
	GPUHours types.Float64 `tfsdk:"gpu_hours"`
	Deleted  types.Bool    `tfsdk:"deleted"`
}

func newUsageDataSource() datasource.DataSource {
	return &listDataSource[usageModel]{
		name: "usage",
		schema: schema.Schema{
			Description: "The project's GPU-hours and charges for a month. This month's numbers change on every read.",
			Attributes: map[string]schema.Attribute{
				"month":           schema.StringAttribute{Optional: true, Computed: true, Description: "YYYY-MM (UTC). Default: this month."},
				"total_gpu_hours": schema.Float64Attribute{Computed: true},
				"servers": items("Servers that used GPU time, deleted ones included.", map[string]schema.Attribute{
					"server_id": text(""),
					"name":      text(""),
					"gpu_model": text("Display name of the GPU."),
					"gpu_count": number(""),
					"gpu_hours": schema.Float64Attribute{Computed: true},
					"deleted":   schema.BoolAttribute{Computed: true},
				}),
				"charges":     text("Charges so far as a decimal string; null when the project has no billing account."),
				"currency":    text(""),
				"rated_until": text("Usage after this time isn't in charges yet."),
			},
		},
		read: func(ctx context.Context, c *api.Client, m *usageModel) error {
			u, err := c.Usage(ctx, m.Month.ValueString())
			if err != nil {
				return err
			}
			m.Month, m.TotalGPUHours = types.StringValue(u.Month), types.Float64Value(u.TotalGpuHours)
			m.Servers = []usageServerItem{}
			for _, s := range u.Servers {
				m.Servers = append(m.Servers, usageServerItem{
					ServerID: types.StringValue(s.ServerId), Name: types.StringValue(s.Name),
					GPUModel: types.StringValue(s.GpuModel), GPUCount: types.Int64Value(int64(s.GpuCount)),
					GPUHours: types.Float64Value(s.GpuHours), Deleted: types.BoolValue(s.Deleted),
				})
			}
			if u.Spend != nil {
				m.Charges, m.Currency = types.StringValue(u.Spend.Amount), types.StringValue(u.Spend.Currency)
				m.RatedUntil = rfc3339(u.Spend.RatedUntil)
			}
			return nil
		},
	}
}
