package provider

import (
	"fmt"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func providerConfig(url string) string {
	return fmt.Sprintf(`
provider "infinitecompute" {
  api_url = %q
  api_key = "ic_ck_test"
}
`, url)
}

// serverConfig is one server with extra attributes.
func serverConfig(url, extra string) string {
	return providerConfig(url) + `
resource "infinitecompute_server" "s" {
  name        = "train"
  server_type = "ada-1x"
  image       = "img-ada"
  ssh_key     = "laptop"
` + extra + `
}
`
}

func planned(action plancheck.ResourceActionType) resource.ConfigPlanChecks {
	return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
		plancheck.ExpectResourceAction("infinitecompute_server.s", action),
	}}
}

func serverAttr(name, value string) resource.TestCheckFunc {
	return resource.TestCheckResourceAttr("infinitecompute_server.s", name, value)
}

// did checks the actions sent so far and that the server was never replaced.
func (f *fakeAPI) did(want ...string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !slices.Equal(f.actions, want) {
			return fmt.Errorf("actions %v, want %v", f.actions, want)
		}
		if f.creates != 1 {
			return fmt.Errorf("the server was replaced (%d creates)", f.creates)
		}
		return nil
	}
}

func TestPowerStateChangesInPlace(t *testing.T) {
	pollEvery = 5 * time.Millisecond
	f, srv := newFakeAPI(t)
	step := func(state, status string, actions ...string) resource.TestStep {
		return resource.TestStep{
			Config:           serverConfig(srv.URL, `power_state = "`+state+`"`),
			ConfigPlanChecks: planned(plancheck.ResourceActionUpdate),
			Check:            resource.ComposeTestCheckFunc(serverAttr("power_state", state), serverAttr("status", status), serverAttr("site", "site-a"), f.did(actions...)),
		}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{ // not managed: reported, and the plan after it is empty
				Config: serverConfig(srv.URL, ""),
				Check:  resource.ComposeTestCheckFunc(serverAttr("power_state", "running"), serverAttr("disk_gb", "50"), f.did()),
			},
			step("stopped", "stopped", "stop"),
			step("parked", "parked", "stop", "park"),
			step("running", "active", "stop", "park", "resume"),
			step("parked", "parked", "stop", "park", "resume", "park"),
			// a parked server has to run before it can be stopped
			step("stopped", "stopped", "stop", "park", "resume", "park", "resume", "stop"),
			step("running", "active", "stop", "park", "resume", "park", "resume", "stop", "start"),
		},
	})
}

func TestPowerStateFollowsChangesMadeElsewhere(t *testing.T) {
	pollEvery = 5 * time.Millisecond
	f, srv := newFakeAPI(t)
	park := func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, s := range f.servers {
			s["status"] = "parked"
		}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: serverConfig(srv.URL, `power_state = "running"`)},
			{ // managed: the next apply resumes it
				PreConfig:        park,
				Config:           serverConfig(srv.URL, `power_state = "running"`),
				ConfigPlanChecks: planned(plancheck.ResourceActionUpdate),
				Check:            f.did("resume"),
			},
			{ // not managed: left as it is
				PreConfig:        park,
				Config:           serverConfig(srv.URL, ""),
				ConfigPlanChecks: planned(plancheck.ResourceActionNoop),
				Check:            f.did("resume"),
			},
		},
	})
}

func TestCreateParkedWithSSH(t *testing.T) {
	pollEvery = 5 * time.Millisecond
	f, srv := newFakeAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{{
			Config: serverConfig(srv.URL, `
  power_state = "parked"
  disk_gb     = 80
  ssh_access  = { enabled = true }`),
			Check: resource.ComposeTestCheckFunc(serverAttr("power_state", "parked"), serverAttr("status", "parked"),
				serverAttr("disk_gb", "80"), serverAttr("ssh_access.port", "21004"), f.did("park")),
		}},
	})
}

func TestResumeWithoutAFreeGPU(t *testing.T) {
	pollEvery = 5 * time.Millisecond
	f, srv := newFakeAPI(t)
	capacity := func(none bool) func() {
		return func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.noCapacity = none
		}
	}
	running := serverConfig(srv.URL, `power_state = "running"`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: serverConfig(srv.URL, `power_state = "parked"`)},
			{PreConfig: capacity(true), Config: running, ExpectError: regexp.MustCompile(`no free GPU of\s+its\s+type`)},
			{ // the server is still there, and the same configuration works once there's room
				PreConfig:        capacity(false),
				Config:           running,
				ConfigPlanChecks: planned(plancheck.ResourceActionUpdate),
				Check:            f.did("park", "resume", "resume"),
			},
		},
	})
}

func TestPowerStateIsValidated(t *testing.T) {
	_, srv := newFakeAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{{
			Config:      serverConfig(srv.URL, `power_state = "off"`),
			ExpectError: regexp.MustCompile(`must be one of running, stopped, parked`),
		}},
	})
}
