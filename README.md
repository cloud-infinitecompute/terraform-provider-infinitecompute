# terraform-provider-infinitecompute

Terraform provider for [Infinite Compute](https://infinitecompute.ai): GPU servers, volumes and SSH access through the public API (`/api/public/v1`). Published on the Terraform Registry as `cloud-infinitecompute/infinitecompute`.

```hcl
terraform {
  required_providers {
    infinitecompute = { source = "cloud-infinitecompute/infinitecompute" }
  }
}

provider "infinitecompute" {} # INFINITECOMPUTE_API_KEY, or api_key = "ic_ck_…"

data "infinitecompute_server_type" "gpu" {
  gpu_model = "rtx6000a" # the GPU models and sites you can use are in your console
}

data "infinitecompute_image" "gpu" {
  gpu_model = data.infinitecompute_server_type.gpu.gpu_model
}

resource "infinitecompute_ssh_key" "me" {
  name       = "laptop"
  public_key = file("~/.ssh/id_ed25519.pub")
}

resource "infinitecompute_server" "train" {
  name        = "train"
  server_type = data.infinitecompute_server_type.gpu.name
  image       = data.infinitecompute_image.gpu.id
  ssh_key     = infinitecompute_ssh_key.me.name
  ssh_access  = { enabled = true }
}

resource "infinitecompute_volume" "data" {
  name    = "datasets"
  size_gb = 200
  site    = data.infinitecompute_server_type.gpu.site
}

resource "infinitecompute_volume_attachment" "data" {
  server_id = infinitecompute_server.train.id
  volume_id = infinitecompute_volume.data.id
}

output "ssh" { value = infinitecompute_server.train.ssh_access.command }
```

| | |
|---|---|
| Resources | `infinitecompute_server`, `infinitecompute_volume`, `infinitecompute_volume_attachment`, `infinitecompute_ssh_key` |
| Data sources, one match | `infinitecompute_server_type` (by name, `gpu_model`, `gpu_count`, `site`), `infinitecompute_image` (by name, `gpu_model`) |
| Data sources, lists | `infinitecompute_server_types`, `infinitecompute_images`, `infinitecompute_servers`, `infinitecompute_volumes`, `infinitecompute_ssh_keys`, `infinitecompute_usage` (a month's GPU-hours and charges) |
| Waits | servers until `active` (default 20 min, `timeouts = { create = "30m" }`), power changes until done (default 45 min, `update`), volumes until available, deletes until gone |
| Retries | every create sends a fresh `Idempotency-Key` |
| Import | servers and volumes by id, SSH keys by name, attachments by `<server_id>/<volume_id>` |

The project's sites come with its server types: `distinct(data.infinitecompute_server_types.all.server_types[*].site)`.

### Stop, start, park and resume

```hcl
resource "infinitecompute_server" "train" {
  # ...
  power_state = "parked" # running, stopped or parked
}
```

`power_state` changes the server in place. **A stopped server keeps its GPU and stays billed; a parked one releases the GPU and keeps the disk.** Resuming needs a free GPU of the server's type: with none free the apply fails, the server stays parked, and you can apply again later. Going from parked to stopped resumes the server first. When `power_state` is set, a change made in the console or with `ic` is undone by the next apply; leave it out to manage the state outside Terraform.

### What replaces a server

The API can't rename or resize a server or volume, so those changes replace it. On a server, only `ssh_access` and `power_state` change in place. These don't replace anything:

- writing the same image or server type another way (its id instead of its name);
- after an import, the first value you give `user_data` or `delete_disk_with_server`. The API doesn't report them, so Terraform records yours with a warning;
- another comment, or a trailing newline, on an SSH public key.

A server that fails to build is saved and marked tainted, so `apply` again replaces it and `destroy` removes it.

## Develop

```bash
go generate ./...   # client from api/openapi-v1.json (the API's published contract)
go test ./...       # unit tests: Terraform runs against an in-memory fake of the API
go build -o ~/.terraform.d/dev/terraform-provider-infinitecompute .
```

Try a local build with a `dev_overrides` CLI config pointing at that directory. The client is generated with `oapi-codegen` after `tools/openapi30` rewrites the API's OpenAPI 3.1 document as 3.0.

## Verifying releases

Release checksums are signed with the key in [`SIGNING-KEY.asc`](SIGNING-KEY.asc) (fingerprint `0F3C 1EFB 76CE DC49 51E2  F948 5D6E 0302 E4F8 F159`); Terraform checks it when it installs the provider from the Registry.
