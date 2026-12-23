package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

func TestListDataSources(t *testing.T) {
	f, srv := newFakeAPI(t)
	site := map[string]any{"id": "site-a", "name": "Site A"}
	f.servers["srv-1"] = map[string]any{"id": "srv-1", "name": "train", "status": "active", "server_type": "ada-1x", "site": site,
		"addresses":  []any{map[string]any{"network": "n", "ip": "fd00::1", "version": 6}, map[string]any{"network": "n", "ip": "10.0.0.9", "version": 4}},
		"volume_ids": []string{"vol-1"}, "created_at": "2026-12-01T00:00:00Z"}
	f.servers["srv-2"] = map[string]any{"id": "srv-2", "name": "eval", "status": "parked"} // the fewest fields the API may send
	f.volumes["vol-1"] = map[string]any{"id": "vol-1", "name": "data", "size_gb": 100, "status": "in_use", "site": site, "attached_to": []string{"srv-1"}}
	f.volumes["vol-2"] = map[string]any{"id": "vol-2", "name": "old", "size_gb": 10, "status": "available", "bootable": true}
	f.keys["laptop"] = map[string]any{"name": "laptop", "type": "ssh", "fingerprint": "fp:laptop", "public_key": "ssh-ed25519 AAAA me"}

	attr := func(source, name, value string) resource.TestCheckFunc {
		return resource.TestCheckResourceAttr("data.infinitecompute_"+source, name, value)
	}
	unset := func(source, name string) resource.TestCheckFunc {
		return resource.TestCheckNoResourceAttr("data.infinitecompute_"+source, name)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{{
			Config: providerConfig(srv.URL) + `
data "infinitecompute_server_types" "all" {}
data "infinitecompute_server_types" "gpu" { gpu_count = 1 }
data "infinitecompute_server_types" "cpu" { gpu_model = "none" }
data "infinitecompute_server_type" "one" { gpu_count = 1 }
data "infinitecompute_images" "all" {}
data "infinitecompute_images" "ada" { gpu_model = "rtx6000a" }
data "infinitecompute_servers" "all" {}
data "infinitecompute_servers" "parked" { status = "parked" }
data "infinitecompute_servers" "none" { name = "nope" }
data "infinitecompute_servers" "here" { site = "site-a" }
data "infinitecompute_volumes" "all" {}
data "infinitecompute_volumes" "data" { name = "data" }
data "infinitecompute_ssh_keys" "mine" {}
data "infinitecompute_usage" "now" {}
data "infinitecompute_usage" "september" { month = "2026-09" }
`,
			Check: resource.ComposeAggregateTestCheckFunc(
				attr("server_types.all", "server_types.#", "2"),
				attr("server_types.gpu", "server_types.#", "1"),
				attr("server_types.gpu", "server_types.0.gpu_memory_gb", "48"),
				attr("server_types.gpu", "server_types.0.price_per_hour", "2.25"),
				attr("server_types.gpu", "server_types.0.site_name", "Site A"),
				attr("server_types.cpu", "server_types.0.name", "cpu-2x"),
				attr("server_types.cpu", "server_types.0.gpu_count", "0"),
				unset("server_types.cpu", "server_types.0.price_per_hour"),
				attr("server_type.one", "name", "ada-1x"),
				attr("images.all", "images.#", "2"),
				attr("images.ada", "images.0.id", "img-ada"),
				attr("images.ada", "images.0.gpu_models.0", "rtx6000a"),
				attr("servers.all", "servers.#", "2"),
				attr("servers.parked", "servers.0.name", "eval"),
				attr("servers.parked", "servers.0.volume_ids.#", "0"),
				unset("servers.parked", "servers.0.site"),
				attr("servers.none", "servers.#", "0"),
				attr("servers.here", "servers.#", "1"),
				attr("servers.here", "servers.0.ip", "10.0.0.9"),
				attr("servers.here", "servers.0.created_at", "2026-12-01T00:00:00Z"),
				attr("volumes.all", "volumes.#", "2"),
				attr("volumes.data", "volumes.0.attached_to.0", "srv-1"),
				attr("volumes.data", "volumes.0.bootable", "false"),
				attr("ssh_keys.mine", "ssh_keys.0.fingerprint", "fp:laptop"),
				attr("usage.now", "month", "2026-12"),
				attr("usage.now", "total_gpu_hours", "33122.1234"),
				attr("usage.now", "servers.0.gpu_hours", "33122.1234"),
				attr("usage.now", "charges", "12.50"),
				attr("usage.september", "month", "2026-09"),
			),
		}},
	})
}
