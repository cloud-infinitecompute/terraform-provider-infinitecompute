# Changelog

## Unreleased

### Added
- `power_state` on `infinitecompute_server` (`running`, `stopped`, `parked`): start, stop, park and resume in place, with an `update` timeout.
- Data sources that list: `infinitecompute_server_types`, `infinitecompute_images`, `infinitecompute_servers`, `infinitecompute_volumes`, `infinitecompute_ssh_keys` and `infinitecompute_usage`.
- `gpu_count` as a filter on `infinitecompute_server_type`, for projects with several sizes of one GPU.

### Changed
- `disk_gb` is read from the server's system disk when you leave it out, and after an import.
- Changes that no longer replace a resource: the same image or server type written by id instead of by name, the first `user_data` or `delete_disk_with_server` after importing a server, and the comment or trailing newline of an SSH public key.

## 0.1.0

First public release.
