package provider

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakeAPI is an in-memory public API: enough of /servers, /volumes, /ssh-keys,
// /server-types and /images for the provider's unit tests. New servers and
// volumes report a transitional status on the first read, like the real API.
type fakeAPI struct {
	mu          sync.Mutex
	servers     map[string]map[string]any
	volumes     map[string]map[string]any
	keys        map[string]map[string]any
	ssh         map[string]bool
	n           int
	idempotency map[string]string
	creates     int
	keyHeader   []string
	actions     []string          // server actions, in order
	noCapacity  bool              // a resume is accepted, then the server falls back to parked
	next        map[string]string // busy server -> the status its action ends in
}

func newFakeAPI(t *testing.T) (*fakeAPI, *httptest.Server) {
	f := &fakeAPI{
		servers: map[string]map[string]any{}, volumes: map[string]map[string]any{},
		keys: map[string]map[string]any{}, ssh: map[string]bool{}, idempotency: map[string]string{},
		next: map[string]string{},
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": msg, "request_id": "req-test"}})
}

func (f *fakeAPI) id(prefix string) string {
	f.n++
	return fmt.Sprintf("%s-%04d", prefix, f.n)
}

// list answers a page with every object, newest first like the real API.
func list(w http.ResponseWriter, objects map[string]map[string]any) {
	ids := slices.Sorted(maps.Keys(objects))
	slices.Reverse(ids)
	data := []any{}
	for _, id := range ids {
		data = append(data, objects[id])
	}
	writeJSON(w, 200, map[string]any{"data": data, "next_cursor": nil})
}

// canonical is what the API reports for a name or id: a type's name, an image's id.
var canonical = map[string]string{"fl-ada": "ada-1x", "fl-cpu": "cpu-2x", "ada-image": "img-ada", "ubuntu-22.04": "img-cpu"}

func canon(v any) any {
	if c, ok := canonical[v.(string)]; ok {
		return c
	}
	return v
}

// advance moves a transitional status on, once per read.
func advance(obj map[string]any, from, to string) {
	if obj["status"] == from {
		obj["status"] = to
	}
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer ic_ck_test" {
		fail(w, 401, "unauthenticated", "bad key")
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	route := r.Method + " " + parts[0]
	if len(parts) > 1 {
		route += "/{id}"
	}
	if len(parts) > 2 {
		route += "/" + parts[2]
	}
	switch route {
	case "GET server-types":
		writeJSON(w, 200, map[string]any{"data": []any{
			map[string]any{"id": "fl-ada", "name": "ada-1x", "vcpus": 32, "ram_gb": 128.0,
				"gpu":  map[string]any{"model": "rtx6000a", "name": "NVIDIA RTX 6000 Ada Generation", "count": 1, "vram_gb": 48},
				"site": map[string]any{"id": "site-a", "name": "Site A"}, "price": map[string]any{"amount": "2.25", "currency": "USD", "per": "hour"}},
			map[string]any{"id": "fl-cpu", "name": "cpu-2x", "vcpus": 2, "ram_gb": 4.0,
				"site": map[string]any{"id": "site-b", "name": "Site B"}},
		}, "next_cursor": nil})
	case "GET images":
		writeJSON(w, 200, map[string]any{"data": []any{
			map[string]any{"id": "img-ada", "name": "ada-image", "status": "active", "visibility": "public", "gpu_models": []string{"rtx6000a"}, "login_user": "ubuntu", "min_disk_gb": 45},
			map[string]any{"id": "img-cpu", "name": "ubuntu-22.04", "status": "active", "visibility": "public", "gpu_models": []string{"none"}},
		}, "next_cursor": nil})
	case "GET ssh-keys":
		var data []any
		for _, k := range f.keys {
			data = append(data, k)
		}
		writeJSON(w, 200, map[string]any{"data": data, "next_cursor": nil})
	case "POST ssh-keys":
		name := body["name"].(string)
		if _, ok := f.keys[name]; ok {
			fail(w, 409, "conflict", "exists")
			return
		}
		f.keys[name] = map[string]any{"name": name, "type": "ssh", "fingerprint": "fp:" + name, "public_key": body["public_key"]}
		writeJSON(w, 201, f.keys[name])
	case "DELETE ssh-keys/{id}":
		delete(f.keys, parts[1])
		w.WriteHeader(204)
	case "POST servers":
		key := r.Header.Get("Idempotency-Key")
		f.keyHeader = append(f.keyHeader, key)
		if sid, ok := f.idempotency[key]; ok && key != "" {
			writeJSON(w, 202, f.servers[sid])
			return
		}
		f.creates++
		sid := f.id("srv")
		disk := body["disk_gb"]
		if disk == nil {
			disk = 50
		}
		boot := sid + "-boot"
		f.volumes[boot] = map[string]any{"id": boot, "name": "", "size_gb": disk, "status": "in_use", "bootable": true,
			"site": map[string]any{"id": "site-a", "name": "Site A"}, "attached_to": []string{sid}}
		f.idempotency[key] = sid
		f.servers[sid] = map[string]any{
			"id": sid, "name": body["name"], "status": "building", "server_type": canon(body["server_type"]),
			"image_id": canon(body["image"]), "volume_ids": []string{boot}, "ssh_key": body["ssh_key"], "site": map[string]any{"id": "site-a", "name": "Site A"},
			"addresses": []any{map[string]any{"network": "net-a", "ip": "10.0.0.9", "version": 4}},
		}
		writeJSON(w, 202, f.servers[sid])
	case "GET servers/{id}":
		s, ok := f.servers[parts[1]]
		if !ok {
			fail(w, 404, "not_found", "Not found.")
			return
		}
		advance(s, "building", "active")
		if to, busy := f.next[parts[1]]; busy {
			if s["status"] == "busy" {
				s["status"] = to
				delete(f.next, parts[1])
			} else {
				s["status"] = "busy"
			}
		}
		if s["status"] == "deleting" {
			delete(f.servers, parts[1])
		}
		if s["status"] == "parked" { // a parked server is on no host, and the API then reports no site
			s = maps.Clone(s)
			s["site"] = nil
		}
		writeJSON(w, 200, s)
	case "DELETE servers/{id}":
		s, ok := f.servers[parts[1]]
		if !ok {
			fail(w, 404, "not_found", "Not found.")
			return
		}
		s["status"] = "deleting"
		delete(f.volumes, parts[1]+"-boot")
		for _, v := range f.volumes {
			if v["attached_to"].([]string) != nil && len(v["attached_to"].([]string)) > 0 && v["attached_to"].([]string)[0] == parts[1] {
				v["attached_to"], v["status"] = []string{}, "available"
			}
		}
		writeJSON(w, 202, s)
	case "GET servers":
		list(w, f.servers)
	case "POST servers/{id}/actions":
		s, action := f.servers[parts[1]], body["action"].(string)
		// from which states, and to which, as the API allows
		allowed := map[string]struct {
			from []string
			to   string
		}{
			"start": {[]string{"stopped"}, "active"}, "stop": {[]string{"active"}, "stopped"},
			"park": {[]string{"active", "stopped"}, "parked"}, "resume": {[]string{"parked"}, "active"},
		}[action]
		if !slices.Contains(allowed.from, s["status"].(string)) {
			fail(w, 409, "conflict", fmt.Sprintf("can't %s while %s", action, s["status"]))
			return
		}
		f.actions = append(f.actions, action)
		f.next[parts[1]] = allowed.to
		if action == "resume" && f.noCapacity {
			f.next[parts[1]] = "parked"
		}
		writeJSON(w, 202, s)
	case "GET usage":
		month := r.URL.Query().Get("month")
		if month == "" {
			month = "2026-12"
		}
		writeJSON(w, 200, map[string]any{"month": month, "start": "2026-12-01T00:00:00Z", "end": "2027-01-01T00:00:00Z",
			"generated_at": "2026-12-20T00:00:00Z", "total_gpu_hours": 33122.1234,
			"servers": []any{map[string]any{"server_id": "srv-9", "name": "old", "gpu_model": "NVIDIA H100 PCIe", "gpu_count": 1, "gpu_hours": 33122.1234, "deleted": true}},
			"spend":   map[string]any{"currency": "USD", "amount": "12.50", "rated_until": "2026-12-19T23:00:00Z", "lines": []any{}}})
	case "GET volumes":
		list(w, f.volumes)
	case "GET servers/{id}/ssh", "PUT servers/{id}/ssh", "DELETE servers/{id}/ssh":
		if _, ok := f.servers[parts[1]]; !ok {
			fail(w, 404, "not_found", "Not found.")
			return
		}
		if r.Method == "PUT" {
			f.ssh[parts[1]] = true
		} else if r.Method == "DELETE" {
			f.ssh[parts[1]] = false
		}
		if f.ssh[parts[1]] {
			writeJSON(w, 200, map[string]any{"state": "open", "host": "gateway.test", "port": 21004, "user": "ubuntu", "command": "ssh -p 21004 ubuntu@gateway.test"})
		} else {
			writeJSON(w, 200, map[string]any{"state": "closed"})
		}
	case "POST volumes":
		vid := f.id("vol")
		f.volumes[vid] = map[string]any{"id": vid, "name": body["name"], "size_gb": body["size_gb"], "status": "creating",
			"site": map[string]any{"id": body["site"], "name": body["site"]}, "attached_to": []string{}}
		writeJSON(w, 202, f.volumes[vid])
	case "GET volumes/{id}":
		v, ok := f.volumes[parts[1]]
		if !ok {
			fail(w, 404, "not_found", "Not found.")
			return
		}
		advance(v, "creating", "available")
		if v["status"] == "deleting" {
			delete(f.volumes, parts[1])
		}
		writeJSON(w, 200, v)
	case "DELETE volumes/{id}":
		v, ok := f.volumes[parts[1]]
		if !ok {
			fail(w, 404, "not_found", "Not found.")
			return
		}
		if len(v["attached_to"].([]string)) > 0 {
			fail(w, 409, "conflict", "The volume is attached: detach it first.")
			return
		}
		v["status"] = "deleting"
		writeJSON(w, 202, v)
	case "POST volumes/{id}/attach":
		v := f.volumes[parts[1]]
		v["attached_to"], v["status"] = []string{body["server_id"].(string)}, "in_use"
		writeJSON(w, 202, v)
	case "POST volumes/{id}/detach":
		v := f.volumes[parts[1]]
		if len(v["attached_to"].([]string)) == 0 {
			fail(w, 409, "conflict", "The volume isn't attached.")
			return
		}
		v["attached_to"], v["status"] = []string{}, "available"
		writeJSON(w, 202, v)
	default:
		fail(w, 404, "not_found", "no route "+route)
	}
}
