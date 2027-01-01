package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	comboIr, comboKh = "203.0.113.50", "198.51.100.50"
	scanIr           = "mem 4100000000\nport tcp 0.0.0.0:22 users:((\"sshd\",pid=1,fd=3))\nport tcp *:443 users:((\"nginx\",pid=9,fd=3))\nv6 2001:db8:1::10/64\nv6route yes\n"
	scanKh           = "mem 2050000000\nport tcp 0.0.0.0:2096 users:((\"xray\",pid=1,fd=3))\nv6 2a01:4f8::5/64\nv6route yes\n"
	probeOK          = `{"ok":true,"carriers":4,"passed":4,"tried":4,"ms":210}`
)

// comboFleet is a fleet whose two servers answer the scan and the data probe.
func comboFleet(t *testing.T) (*fakeFleet, *testPanel) {
	f := useFakeFleet(t)
	f.host(comboIr).reply = map[string]string{"/proc/meminfo)\"\nss": scanIr, "/probe": probeOK}
	f.host(comboKh).reply = map[string]string{"/proc/meminfo)\"\nss": scanKh}
	p := newTestPanel(t)
	p.login(testPassword)
	return f, p
}

type comboJob struct {
	Steps              []fleetStep
	Done, OK           bool
	Iran, Kharej, Link string
	Tail               string
}

func (p *testPanel) combo(t *testing.T, body map[string]any) comboJob {
	t.Helper()
	if w := p.do("POST", "/api/combo", body, true); w.Code != http.StatusOK {
		t.Fatalf("combo %v: %d %s", body["type"], w.Code, w.Body)
	}
	var r struct{ Job comboJob }
	for i := 0; i < 500; i++ {
		_ = json.NewDecoder(p.do("GET", "/api/combo", nil, false).Body).Decode(&r)
		if r.Job.Done {
			return r.Job
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the build did not finish")
	return r.Job
}

func comboNew(ip string) map[string]any { return map[string]any{"ip": ip, "password": "pw"} }

func deployed(t *testing.T, h *fakeHost) Config {
	t.Helper()
	_, in, ok := h.ran(`"$BIN" -config "$tmp" -check`)
	if !ok {
		t.Fatal("no tunnel was deployed on " + h.name)
	}
	var c Config
	if err := json.Unmarshal([]byte(in), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestComboBuildsEveryTypeOnTwoNewServers(t *testing.T) {
	for _, c := range []struct {
		typ, listen, dial, mode string
	}{
		{"tls", "0.0.0.0:8443", comboIr + ":8443", ""}, // 443 is nginx's
		{"tls6", "[2001:db8:1::10]:8443", "[2001:db8:1::10]:8443", ""},
		{"gre", "11.10.10.1:18443", "11.10.10.1:18443", "gre"},
		{"esp", "11.10.10.1:18443", "11.10.10.1:18443", "esp"},
	} {
		t.Run(c.typ, func(t *testing.T) {
			f, p := comboFleet(t)
			j := p.combo(t, map[string]any{"type": c.typ, "iran": comboNew(comboIr), "kharej": comboNew(comboKh), "ports": "2096, ۸۰۸۰, 8081:8080", "udp_ports": "51820"})
			if !j.OK {
				t.Fatalf("%+v\n%s", j.Steps, j.Tail)
			}
			ic, kc := deployed(t, f.host(comboIr)), deployed(t, f.host(comboKh))
			listen, tr := ic.Listen, "tls"
			if c.typ == "esp" {
				listen, tr = ic.TCPListen, "tcp"
			}
			if listen != c.listen || !ic.Reverse || ic.MuxVersion != 2 || ic.PSK != kc.PSK {
				t.Errorf("iran end: %+v", ic)
			}
			if len(kc.Endpoints) != 1 || kc.Endpoints[0].Server != c.dial || kc.Endpoints[0].Transport != tr {
				t.Errorf("kharej end dials %+v", kc.Endpoints)
			}
			if ic.Camouflage != (c.mode == "") || ic.Carriers != 4 {
				t.Errorf("camouflage %v, carriers %d", ic.Camouflage, ic.Carriers)
			}
			l := p.s.loadTopology().Links[0]
			if l.Combo != c.typ || l.ID != j.Link || l.Tunnel == "" || l.Ports != "2096, 8080, 8081:8080" {
				t.Errorf("stored cable %+v", l)
			}
			cmd, _, ok := f.host(comboIr).ran("provision")
			if ok != (c.mode != "") {
				t.Fatalf("kernel part built: %v", ok)
			}
			if ok {
				for _, want := range []string{"MIDOS_MODE='" + c.mode + "'", "MIDOS_MTU='" + comboMTU[c.mode] + "'", "MIDOS_PEERS='" + comboKh + ":"} {
					if !strings.Contains(cmd, want) {
						t.Errorf("provision lacks %s: %s", want, cmd)
					}
				}
				if strings.Contains(cmd, "_TCP=") || strings.Contains(cmd, "_UDP=") {
					t.Error("the kernel tunnel took the relay's ports: " + cmd)
				}
			}

			// deleting it cleans both servers
			if w := p.do("POST", "/api/fleet/unlink", map[string]any{"id": l.ID}, true); w.Code != http.StatusOK {
				t.Fatalf("unlink: %d %s", w.Code, w.Body)
			}
			for _, ip := range []string{comboIr, comboKh} {
				// each unit in a command of its own: systemctl stops neither when
				// one of two it is given does not exist
				if cmd, _, ok := f.host(ip).ran("rm -f \"/etc/Midos-tunnel/tunnels/"); !ok || !strings.Contains(cmd, `disable --now "$U"`) {
					t.Errorf("%s kept the relay: %s", ip, cmd)
				}
				if _, _, ok := f.host(ip).ran(" teardown"); ok != (c.mode != "") {
					t.Errorf("%s: kernel teardown %v", ip, ok)
				}
			}
		})
	}
}

func TestComboFailureUndoesEverythingAndKeepsTheServers(t *testing.T) {
	f, p := comboFleet(t)
	f.host(comboIr).reply["/probe"] = `{"ok":false,"carriers":4,"passed":0,"tried":4,"error":"timeout"}`
	j := p.combo(t, map[string]any{"type": "gre", "iran": comboNew(comboIr), "kharej": comboNew(comboKh), "ports": "2096"})
	if j.OK || j.Link != "" {
		t.Fatalf("%+v", j)
	}
	if s := j.Steps[len(j.Steps)-2]; s.State != "bad" || !strings.Contains(s.Note, "داده از آن رد نمی‌شود") {
		t.Errorf("reason: %+v", s)
	}
	top := p.s.loadTopology()
	if len(top.Links) != 0 || len(top.Nodes) < 2 {
		t.Errorf("left behind: %+v", top)
	}
	for _, ip := range []string{comboIr, comboKh} {
		if _, _, ok := f.host(ip).ran(" teardown"); !ok {
			t.Errorf("%s kept the kernel tunnel", ip)
		}
	}
	// the servers are known now: another type needs no password
	f.host(comboIr).reply["/probe"] = probeOK
	if j := p.combo(t, map[string]any{"type": "tls", "iran": map[string]any{"id": j.Iran}, "kharej": map[string]any{"id": j.Kharej}, "ports": "2096"}); !j.OK {
		t.Fatalf("second try: %+v", j.Steps)
	}
}

func TestComboRefusesWhatCannotWork(t *testing.T) {
	f, p := comboFleet(t)
	ir, kh := addServer(t, p, "iran", comboIr), addServer(t, p, "kharej", comboKh)
	body := func(typ, ports string) map[string]any {
		return map[string]any{"type": typ, "iran": map[string]any{"id": ir}, "kharej": map[string]any{"id": kh}, "ports": ports}
	}
	for name, b := range map[string]map[string]any{
		"unknown type": body("magic", "2096"), "no port": body("tls", ""), "bad port": body("tls", "99999"),
		"new server without login": {"type": "tls", "iran": map[string]any{"id": ir}, "kharej": map[string]any{"ip": "198.51.100.9"}, "ports": "1"},
		"ends swapped":             {"type": "tls", "iran": map[string]any{"id": kh}, "kharej": map[string]any{"id": ir}, "ports": "1"},
	} {
		if w := p.do("POST", "/api/combo", b, true); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	// what only the servers can tell stops the build before it changes anything
	scan := "/proc/meminfo)\"\nss"
	for _, c := range []struct{ name, typ, ports, ir, kh, want string }{
		{"port in use", "tls", "443", scanIr, scanKh, "nginx"},
		{"port forwarded", "tls", "5000", scanIr + "nat -A PREROUTING -p tcp -m multiport --dports 80,4990:5010 -j DNAT --to-destination 1.2.3.4\n", scanKh, "iptables"},
		{"every port forwarded", "tls", "5000", scanIr + "nat -A MIDOS_PRE -p tcp -j DNAT --to-destination 11.10.10.2\n", scanKh, "همهٔ پورت‌ها"},
		{"no IPv6", "tls6", "2096", "mem 1\nv6 fd00::1/64\nv6route yes\n", scanKh, "IPv6"},
		{"foreign kernel tunnel in Iran", "gre", "2096", scanIr + "kernel yes\n", scanKh, "تانل کرنلی دیگری"},
		{"foreign kernel tunnel abroad", "esp", "2096", scanIr, scanKh + "kernel yes\n", "تانل کرنلی دیگری"},
	} {
		f.host(comboIr).reply[scan], f.host(comboKh).reply[scan] = c.ir, c.kh
		j := p.combo(t, body(c.typ, c.ports))
		if last := j.Steps[len(j.Steps)-1]; j.OK || len(j.Steps) != 1 || !strings.Contains(last.Note, c.want) {
			t.Errorf("%s: %+v", c.name, j.Steps)
		}
	}
	for _, ip := range []string{comboIr, comboKh} {
		for _, touch := range []string{" provision", " teardown", "-check"} {
			if _, _, ok := f.host(ip).ran(touch); ok {
				t.Errorf("%s was changed (%s)", ip, touch)
			}
		}
	}
}

func TestComboSharesTheHubWithKernelCables(t *testing.T) {
	f, p := comboFleet(t)
	ir, kh := addServer(t, p, "iran", comboIr), addServer(t, p, "kharej", comboKh)
	kh2 := addServer(t, p, "kharej", "198.51.100.61")
	_ = p.s.updateTopology(func(x *topology) error {
		x.Links = []topoLink{{ID: "k1", A: ir, B: kh2, Kind: "kernel", Mode: "gre", Ports: "7000", Tunnel: "kernel", PSK: "0123456789abcdef", Slot: 1}}
		return nil
	})
	f.host(comboIr).reply["/proc/meminfo)\"\nss"] = scanIr + "kernel yes\n"
	body := func(typ, ports string) map[string]any {
		return map[string]any{"type": typ, "iran": map[string]any{"id": ir}, "kharej": map[string]any{"id": kh}, "ports": ports}
	}
	if w := p.do("POST", "/api/combo", body("esp", "2096"), true); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "MOI") {
		t.Errorf("another mode on the same hub: %d %s", w.Code, w.Body)
	}
	if w := p.do("POST", "/api/combo", body("gre", "7000"), true); w.Code != http.StatusBadRequest {
		t.Errorf("a port of another location: %d %s", w.Code, w.Body)
	}
	j := p.combo(t, body("gre", "2096"))
	if !j.OK {
		t.Fatalf("%+v\n%s", j.Steps, j.Tail)
	}
	if ic := deployed(t, f.host(comboIr)); ic.Listen != "11.10.10.5:18443" {
		t.Errorf("second slot listens on %s", ic.Listen)
	}
	cmd, _, _ := f.host(comboIr).ran("provision")
	for _, want := range []string{"198.51.100.61:", comboKh + ":", "MIDOS_PEER_1_TCP='7000'", "MIDOS_PSK='0123456789abcdef'"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("hub lacks %s: %s", want, cmd)
		}
	}
	// the other cable cannot be moved to a mode the combined tunnel does not use
	if w := p.do("POST", "/api/fleet/edit", map[string]any{"id": "k1", "kind": "kernel", "mode": "esp", "ports": "7000"}, true); w.Code != http.StatusBadRequest {
		t.Errorf("mode change: %d %s", w.Code, w.Body)
	}
	// an edit changes the ports only, a page's save changes nothing
	if w := p.do("POST", "/api/fleet/edit", map[string]any{"id": j.Link, "kind": "direct", "transport": "kcp", "port": 1, "ports": "2096, 2097"}, true); w.Code != http.StatusOK {
		t.Fatalf("edit: %d %s", w.Code, w.Body)
	}
	l, _ := linkByID(p.s.loadTopology(), j.Link)
	if l.Ports != "2096, 2097" || l.Transport != "tls" || l.Port != 18443 || l.Combo != "gre" || l.Slot != 2 {
		t.Errorf("after the edit: %+v", l)
	}
	// removing it rebuilds the hub for the one that stays
	if w := p.do("POST", "/api/fleet/unlink", map[string]any{"id": j.Link}, true); w.Code != http.StatusOK {
		t.Fatalf("unlink: %d %s", w.Code, w.Body)
	}
	if _, _, ok := f.host(comboIr).ran(" teardown"); ok {
		t.Error("the hub lost its other location")
	}
	if _, _, ok := f.host("198.51.100.61").ran(" teardown"); ok {
		t.Error("the other location was torn down")
	}
}

func TestComboOnThisServerGuardsItsKernelTunnel(t *testing.T) {
	f, p := comboFleet(t)
	f.host("self").reply = f.host(comboIr).reply
	j := p.combo(t, map[string]any{"type": "gre", "iran": map[string]any{"id": "self"}, "kharej": comboNew(comboKh), "ports": "2096"})
	if !j.OK || p.s.loadTopology().SelfRole != "iran" {
		t.Fatalf("%+v\n%s", j.Steps, j.Tail)
	}
	for _, path := range []string{"/api/kernel/create", "/api/kernel/teardown"} {
		if w := p.do("POST", path, map[string]any{}, true); w.Code != http.StatusConflict {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestComboHoldsOtherBuildsBack(t *testing.T) {
	_, p := comboFleet(t)
	p.s.combo = &comboRun{typ: "tls"}
	for _, path := range []string{"/api/fleet/apply", "/api/fleet/unlink", "/api/fleet/edit", "/api/kernel/create"} {
		if w := p.do("POST", path, map[string]any{}, true); w.Code != http.StatusConflict {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	// and a page cannot make a cable of its own look like a combined one
	top := topology{Links: []topoLink{{ID: "x", Kind: "direct", Combo: "gre"}}}
	mergeServerOwned(&top, topology{})
	if top.Links[0].Combo != "" {
		t.Error("the browser set combo")
	}
}

// On a fresh panel the pages get empty lists: a null one left the form blank.
func TestFleetOfAFreshPanelHasLists(t *testing.T) {
	_, p := comboFleet(t)
	if b := p.do("GET", "/api/fleet", nil, false).Body.String(); !strings.Contains(b, `"links":[]`) || strings.Contains(b, `"nodes":null`) {
		t.Errorf("fresh fleet: %s", b)
	}
}
