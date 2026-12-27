package provider

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func TestAnotherNameForTheSameThingDoesNotReplace(t *testing.T) {
	pollEvery = 5 * time.Millisecond
	f, srv := newFakeAPI(t)
	byID := strings.NewReplacer(`"ada-1x"`, `"fl-ada"`)
	byName := strings.NewReplacer(`"img-ada"`, `"ada-image"`)
	base := serverConfig(srv.URL, "")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: base},
			{
				Config:           byID.Replace(byName.Replace(base)),
				ConfigPlanChecks: planned(plancheck.ResourceActionUpdate),
				Check:            resource.ComposeTestCheckFunc(serverAttr("image", "ada-image"), serverAttr("image_id", "img-ada"), f.did()),
			},
			{Config: base, ConfigPlanChecks: planned(plancheck.ResourceActionUpdate), Check: f.did()},
		},
	})
}

func TestRealChangesStillReplace(t *testing.T) {
	pollEvery = 5 * time.Millisecond
	for _, change := range []struct{ old, new string }{
		{`"img-ada"`, `"ubuntu-22.04"`},
		{`"ada-1x"`, `"cpu-2x"`},
		{`"train"`, `"other"`},
		{`"laptop"`, `"desktop"`},
		{"\n}\n", "\n  disk_gb = 100\n}\n"},
		{"\n}\n", "\n  user_data = \"#cloud-config\"\n}\n"},
		{"\n}\n", "\n  delete_disk_with_server = false\n}\n"},
	} {
		t.Run(strings.TrimSpace(change.new), func(t *testing.T) {
			_, srv := newFakeAPI(t)
			first := serverConfig(srv.URL, "")
			i := strings.LastIndex(first, change.old)
			second := first[:i] + change.new + first[i+len(change.old):]
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: factories,
				Steps: []resource.TestStep{
					{Config: first},
					{Config: second, ConfigPlanChecks: planned(plancheck.ResourceActionReplace)},
				},
			})
		})
	}
}

// An import must not end in a plan to destroy the server because the
// configuration says something the API can't report or writes a name for an id.
func TestImportThenApplyKeepsTheServer(t *testing.T) {
	pollEvery = 5 * time.Millisecond
	f, srv := newFakeAPI(t)
	f.servers["srv-old"] = map[string]any{
		"id": "srv-old", "name": "train", "status": "active", "server_type": "ada-1x", "image_id": "img-ada",
		"ssh_key": "laptop", "site": map[string]any{"id": "site-a", "name": "Site A"}, "volume_ids": []string{"srv-old-boot"},
		"addresses": []any{map[string]any{"network": "net-a", "ip": "10.0.0.7", "version": 4}},
	}
	f.volumes["srv-old-boot"] = map[string]any{"id": "srv-old-boot", "name": "", "size_gb": 120, "status": "in_use", "bootable": true,
		"attached_to": []string{"srv-old"}}
	f.creates = 1
	config := strings.Replace(serverConfig(srv.URL, `
  disk_gb                 = 120
  delete_disk_with_server = false
  user_data               = "#cloud-config"
  ssh_access              = { enabled = true }`), `"img-ada"`, `"ada-image"`, 1)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: config, ResourceName: "infinitecompute_server.s", ImportState: true,
				ImportStateId: "srv-old", ImportStatePersist: true,
			},
			{
				Config:           config,
				ConfigPlanChecks: planned(plancheck.ResourceActionUpdate),
				Check:            resource.ComposeTestCheckFunc(serverAttr("id", "srv-old"), serverAttr("disk_gb", "120"), f.did()),
			},
			{ // the grace ends with the first apply: from here on a change is a change
				Config:           strings.Replace(config, "delete_disk_with_server = false", "delete_disk_with_server = true", 1),
				ConfigPlanChecks: planned(plancheck.ResourceActionReplace),
			},
		},
	})
}

// The API reports no site for a parked server, so an import can't know it until the resume.
func TestImportParkedThenResume(t *testing.T) {
	pollEvery = 5 * time.Millisecond
	f, srv := newFakeAPI(t)
	f.servers["srv-old"] = map[string]any{"id": "srv-old", "name": "train", "status": "parked", "server_type": "ada-1x",
		"image_id": "img-ada", "ssh_key": "laptop", "site": map[string]any{"id": "site-a", "name": "Site A"}, "volume_ids": []string{"b"}}
	f.volumes["b"] = map[string]any{"id": "b", "name": "", "size_gb": 50, "status": "in_use", "bootable": true, "attached_to": []string{"srv-old"}}
	f.creates = 1
	config := serverConfig(srv.URL, `power_state = "running"`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: config, ResourceName: "infinitecompute_server.s", ImportState: true, ImportStateId: "srv-old", ImportStatePersist: true},
			{Config: config, ConfigPlanChecks: planned(plancheck.ResourceActionUpdate),
				Check: resource.ComposeTestCheckFunc(serverAttr("status", "active"), serverAttr("site", "site-a"), f.did("resume"))},
		},
	})
}

func TestImportedDiskSizeIsReal(t *testing.T) {
	pollEvery = 5 * time.Millisecond
	f, srv := newFakeAPI(t)
	f.servers["srv-old"] = map[string]any{"id": "srv-old", "name": "train", "status": "active", "server_type": "ada-1x",
		"image_id": "img-ada", "ssh_key": "laptop", "volume_ids": []string{"b"}}
	f.volumes["b"] = map[string]any{"id": "b", "name": "", "size_gb": 120, "status": "in_use", "bootable": true, "attached_to": []string{"srv-old"}}
	config := serverConfig(srv.URL, `disk_gb = 50`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: config, ResourceName: "infinitecompute_server.s", ImportState: true, ImportStateId: "srv-old", ImportStatePersist: true},
			{Config: config, ConfigPlanChecks: planned(plancheck.ResourceActionReplace)},
		},
	})
}

func keyConfig(url, key string) string {
	return providerConfig(url) + fmt.Sprintf(`
resource "infinitecompute_ssh_key" "k" {
  name       = "laptop"
  public_key = %q
}
`, key)
}

func TestSSHKeyCommentAndNewline(t *testing.T) {
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItest"
	f, srv := newFakeAPI(t)
	f.keys["laptop"] = map[string]any{"name": "laptop", "type": "ssh", "fingerprint": "fp", "public_key": key + " me@laptop"}
	expect := func(action plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction("infinitecompute_ssh_key.k", action)}}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: keyConfig(srv.URL, key), ResourceName: "infinitecompute_ssh_key.k", ImportState: true, ImportStateId: "laptop", ImportStatePersist: true},
			{Config: keyConfig(srv.URL, key+" me@laptop\n"), ConfigPlanChecks: expect(plancheck.ResourceActionUpdate)},
			{Config: keyConfig(srv.URL, key+"\n"), ConfigPlanChecks: expect(plancheck.ResourceActionUpdate),
				Check: func(*terraform.State) error {
					if f.keys["laptop"]["public_key"] != key+" me@laptop" {
						return fmt.Errorf("the key was replaced")
					}
					return nil
				}},
			{Config: keyConfig(srv.URL, "ssh-ed25519 AAAAOther me@laptop"), ConfigPlanChecks: expect(plancheck.ResourceActionReplace)},
		},
	})
}
