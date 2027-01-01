package main

// Combined tunnels: the page where a person picks a type and two servers, and
// the panel does the rest. It chooses the carrier port, the tuning and the
// addresses, builds the tunnel on both servers, and then pushes real data
// through it: on a filtered route a tunnel can look connected while nothing
// gets across. A build that fails is taken off both servers again.
//
// All of them are relays the Kharej server opens towards Iran, since flows
// opened from Iran are the ones most often cut:
//
//	tls   a TLS relay over IPv4
//	tls6  the same over the two servers' IPv6, which is often left unfiltered
//	gre   the relay inside a MOI kernel tunnel between the two servers
//	esp   the relay inside an encrypted ESP kernel tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var comboTypes = []string{"tls", "tls6", "gre", "esp"}

// comboMTU is the inner MTU of the kernel part, low enough for the narrowest
// outer path measured so far (1394).
var comboMTU = map[string]string{"gre": "1360", "esp": "1320"}

const comboTimeout = time.Hour

// comboRun is one build and what it is building.
type comboRun struct {
	fleetJob
	typ          string
	iran, kharej string // node ids, once known
	link         string // the cable, while it exists
}

type comboEnd struct {
	ID       string `json:"id"` // a server of the fleet, or "" for a new one
	Label    string `json:"label"`
	IP       string `json:"ip"`
	SSHPort  int    `json:"ssh_port"`
	SSHUser  string `json:"ssh_user"`
	Password string `json:"password"`
	Key      string `json:"key"`
}

type comboReq struct {
	Type     string   `json:"type"`
	Iran     comboEnd `json:"iran"`
	Kharej   comboEnd `json:"kharej"`
	Ports    string   `json:"ports"`
	UDPPorts string   `json:"udp_ports"`
}

// comboCable is the cable of a type before its servers were looked at.
func comboCable(typ, ports, udp string) topoLink {
	l := topoLink{Kind: "direct", Combo: typ, Reverse: true, Transport: "tls", MuxVersion: 2,
		Ports: strings.Join(splitList(ports), ", "), UDPPorts: strings.Join(splitList(udp), ", "), Preset: "balance", Carriers: 2}
	switch typ {
	case "tls", "tls6":
		l.Camouflage, l.Pad = true, true
	case "esp":
		l.Transport = "tcp" // ESP already hides and encrypts it
	}
	return l
}

// comboSpeed picks the tuning from the smaller server's memory.
func comboSpeed(l *topoLink, mem uint64) {
	switch {
	case mem < 1500<<20:
		l.Preset, l.Carriers = "balance", 2
	case mem < 3000<<20:
		l.Preset, l.Carriers = "turbo", 4
	default:
		l.Preset, l.Carriers = "aggressive", 6
	}
}

// innerIP is a server's address inside the kernel tunnel of a slot, as the
// kernel installer numbers them.
func innerIP(slot int, iran bool) string {
	n := 4*slot - 2
	if iran {
		n--
	}
	return fmt.Sprintf("11.10.10.%d", n)
}

// comboIranHost is the address the relay's Iran end listens on and the Kharej
// end dials; for every cable that is not a combined one, the public address.
func comboIranHost(ctx context.Context, l topoLink, iran fleetEnd) (string, error) {
	switch l.Combo {
	case "tls6":
		sc, err := scanServer(ctx, iran)
		if err != nil {
			return "", err
		}
		if sc.v6 == "" {
			return "", fmt.Errorf("سرور «%s» آدرس IPv6 عمومی ندارد", nodeName(iran.node))
		}
		return sc.v6, nil
	case "gre", "esp":
		if l.Slot < 1 {
			return "", errors.New("تانل کرنلی این کابل هنوز ساخته نشده است")
		}
		return innerIP(l.Slot, true), nil
	}
	return iran.host, nil
}

// ---------------------------------------------------------------------------
// looking at a server before anything is changed
// ---------------------------------------------------------------------------

const comboScanScript = `export LC_ALL=C
echo "mem $(awk '/^MemTotal/{printf "%.0f", $2*1024}' /proc/meminfo)"
ss -lntup 2>/dev/null | tail -n +2 | awk '{print "port", $1, $5, $7}'
iptables -t nat -S 2>/dev/null | grep -E -- '-j (DNAT|REDIRECT)' | sed 's/^/nat /'
[ -f /etc/Midos-tunnel/config ] && echo "kernel yes"
ip -6 -o addr show scope global 2>/dev/null | grep -vE 'temporary|deprecated|tentative|dadfailed' | awk '{print "v6", $4}'
ip -6 route show default 2>/dev/null | grep -v unreachable | grep -q . && echo "v6route yes"
true
`

type serverScan struct {
	mem     uint64
	ports   map[string]string // "tcp/443" -> the program listening there ("" unknown)
	kernel  bool              // a kernel tunnel is configured
	catches bool              // and it takes every port
	v6      string            // a public IPv6 address with a way out
}

var natPortsRE = regexp.MustCompile(`--dports? (\S+)`)

func scanServer(ctx context.Context, e fleetEnd) (serverScan, error) {
	out, err := runOut(ctx, e.ex, comboScanScript)
	if err != nil {
		return serverScan{}, fmt.Errorf("بررسی سرور «%s» ناموفق بود: %w", nodeName(e.node), err)
	}
	return parseScan(out), nil
}

func parseScan(out string) serverScan {
	sc := serverScan{ports: map[string]string{}}
	route := false
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "mem":
			sc.mem, _ = strconv.ParseUint(f[1], 10, 64)
		case "port":
			if len(f) < 3 {
				continue
			}
			i := strings.LastIndexByte(f[2], ':')
			who := ""
			if len(f) > 3 {
				if q := strings.Split(f[3], `"`); len(q) > 1 {
					who = q[1]
				}
			}
			sc.ports[f[1]+"/"+f[2][i+1:]] = who
		case "nat":
			sc.addNAT(line)
		case "kernel":
			sc.kernel = true
		case "v6route":
			route = true
		case "v6":
			// the public range only: not a private (ULA) address
			p, err := netip.ParsePrefix(f[1])
			if err == nil && sc.v6 == "" && netip.MustParsePrefix("2000::/3").Contains(p.Addr()) {
				sc.v6 = p.Addr().String()
			}
		}
	}
	if !route {
		sc.v6 = ""
	}
	return sc
}

// addNAT notes the ports a rule sends elsewhere: a program listening on one of
// them would never see a packet.
func (sc *serverScan) addNAT(rule string) {
	if strings.Contains(rule, "-A OUTPUT ") {
		return // only what the server itself sends
	}
	var protos []string
	for _, p := range []string{"tcp", "udp"} {
		if strings.Contains(rule, "-p "+p) {
			protos = append(protos, p)
		}
	}
	m := natPortsRE.FindStringSubmatch(rule)
	if m == nil {
		if strings.Contains(rule, "-A MIDOS_PRE ") {
			sc.catches = true
		}
		return
	}
	for _, part := range strings.Split(m[1], ",") {
		lo, hi, isRange := strings.Cut(part, ":")
		a, _ := strconv.Atoi(lo)
		b := a
		if isRange {
			b, _ = strconv.Atoi(hi)
		}
		for n := a; n > 0 && n <= b && n <= 65535; n++ {
			for _, p := range protos {
				sc.ports[p+"/"+strconv.Itoa(n)] = "iptables"
			}
		}
	}
}

// comboPorts reads the two port fields of a cable.
func comboPorts(l topoLink) (tcp, udp []portMap, err error) {
	if tcp, err = parsePortList(splitList(l.Ports)); err == nil {
		udp, err = parsePortList(splitList(l.UDPPorts))
	}
	return tcp, udp, err
}

// planCombo fits a cable to its two servers: the address family, a free
// carrier port and the tuning. warn lists what may need a look but does not
// stop the build. hubHas tells whether the Iran server's kernel tunnel, if any,
// is the panel's own.
func planCombo(l *topoLink, ir, kh serverScan, hubHas bool) (warn string, err error) {
	tcp, udp, err := comboPorts(*l)
	if err != nil {
		return "", err
	}
	if ir.catches {
		return "", errors.New("تانل کرنلی فعلی سرور ایران همهٔ پورت‌ها را به خودش می‌برد؛ اول آن را حذف کنید یا حالتش را «پورت جدا» کنید")
	}
	if hasKernel(*l) {
		if ir.kernel && !hubHas {
			return "", errors.New("روی سرور ایران از قبل تانل کرنلی دیگری هست که این پنل نساخته؛ اول آن را حذف کنید یا نوع دیگری را انتخاب کنید")
		}
		if kh.kernel {
			return "", errors.New("روی سرور خارج از قبل تانل کرنلی دیگری هست؛ اول آن را حذف کنید یا نوع دیگری را انتخاب کنید")
		}
	}
	if l.Combo == "tls6" {
		if ir.v6 == "" {
			return "", errors.New("سرور ایران IPv6 عمومی ندارد؛ نوع دیگری را انتخاب کنید")
		}
		if kh.v6 == "" {
			return "", errors.New("سرور خارج IPv6 عمومی ندارد؛ نوع دیگری را انتخاب کنید")
		}
	}
	mine := map[int]bool{}
	for _, set := range []struct {
		proto string
		maps  []portMap
	}{{"tcp", tcp}, {"udp", udp}} {
		for _, m := range set.maps {
			if set.proto == "tcp" {
				mine[int(m.local)] = true
			}
			if who, used := ir.ports[fmt.Sprintf("%s/%d", set.proto, m.local)]; used {
				return "", fmt.Errorf("پورت %d روی سرور ایران از قبل در اختیار «%s» است؛ آن را آزاد کنید یا پورت دیگری بدهید (مثلاً %d:%d)",
					m.local, firstNonEmpty(who, "?"), int(m.local)%65000+1, m.remote)
			}
		}
	}
	candidates := []int{443, 8443, 2053, 2083, 2087, 2096}
	if hasKernel(*l) {
		candidates = []int{18443, 18444, 18445, 18446, 18447}
	}
	for _, p := range candidates {
		if _, used := ir.ports["tcp/"+strconv.Itoa(p)]; !used && !mine[p] {
			l.Port = p
			break
		}
	}
	if l.Port == 0 {
		return "", errors.New("پورت آزادی برای اتصال دو سرور روی سرور ایران پیدا نشد")
	}
	comboSpeed(l, min(ir.mem, kh.mem))

	var silent []string
	for _, m := range tcp {
		if m.host != "" {
			continue
		}
		if _, ok := kh.ports[fmt.Sprintf("tcp/%d", m.remote)]; !ok && len(silent) < 8 {
			silent = append(silent, strconv.Itoa(int(m.remote)))
		}
	}
	if len(silent) > 0 {
		warn = "روی سرور خارج هنوز سرویسی به این پورت‌ها گوش نمی‌دهد: " + strings.Join(silent, ", ")
	}
	return warn, nil
}

// ---------------------------------------------------------------------------
// building
// ---------------------------------------------------------------------------

func (s *panelServer) comboBusy() bool {
	s.fleetMu.Lock()
	defer s.fleetMu.Unlock()
	return s.combo != nil && !s.combo.view().Done
}

// whenNoCombo keeps a handler that rebuilds tunnels away from the servers
// while a combined tunnel is being built on them.
func (s *panelServer) whenNoCombo(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.comboBusy() {
			jsonError(w, http.StatusConflict, "یک تانل ترکیبی در حال ساخت است؛ تا پایان آن صبر کنید")
			return
		}
		h(w, r)
	}
}

// keepComboKernel refuses to replace or remove this server's kernel tunnel by
// hand while a combined tunnel runs over it.
func (s *panelServer) keepComboKernel(h http.HandlerFunc) http.HandlerFunc {
	return s.whenNoCombo(func(w http.ResponseWriter, r *http.Request) {
		for _, l := range s.loadTopology().Links {
			if l.Combo != "" && hasKernel(l) && (l.A == "self" || l.B == "self") {
				jsonError(w, http.StatusConflict, "یک تانل ترکیبی از تانل کرنلی این سرور استفاده می‌کند؛ اول آن را از بخش «تانل ترکیبی» حذف کنید")
				return
			}
		}
		h(w, r)
	})
}

func (s *panelServer) handleComboGet(w http.ResponseWriter, _ *http.Request) {
	s.fleetMu.Lock()
	run := s.combo
	s.fleetMu.Unlock()
	if run == nil {
		jsonOK(w, map[string]any{"job": nil})
		return
	}
	run.mu.Lock()
	d := struct {
		*fleetJobView
		Type   string `json:"type"`
		Iran   string `json:"iran"`
		Kharej string `json:"kharej"`
		Link   string `json:"link"`
	}{nil, run.typ, run.iran, run.kharej, run.link}
	run.mu.Unlock()
	d.fleetJobView = run.view()
	jsonOK(w, map[string]any{"job": d})
}

func (s *panelServer) handleComboCreate(w http.ResponseWriter, r *http.Request) {
	var req comboReq
	if err := readJSON(r, &req); err != nil {
		jsonError(w, http.StatusBadRequest, "bad request")
		return
	}
	if err := s.checkCombo(&req); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	run := &comboRun{typ: req.Type, iran: req.Iran.ID, kharej: req.Kharej.ID}
	run.started = time.Now()
	s.fleetMu.Lock()
	if s.combo != nil && !s.combo.view().Done {
		s.fleetMu.Unlock()
		jsonError(w, http.StatusConflict, "یک تانل ترکیبی در حال ساخت است؛ تا پایان آن صبر کنید")
		return
	}
	s.combo = run
	s.fleetMu.Unlock()
	s.audit(r, "combo-create", req.Type)
	go s.buildCombo(run, req)
	jsonOK(w, map[string]any{"ok": true})
}

// checkCombo refuses a request that could not be built, as far as that can be
// told without touching a server. A new server that is in fact one of the
// fleet's is turned into that one.
func (s *panelServer) checkCombo(req *comboReq) error {
	if !slices.Contains(comboTypes, req.Type) {
		return errors.New("نوع تانل را انتخاب کنید")
	}
	l := comboCable(req.Type, req.Ports, req.UDPPorts)
	if err := checkCable(l); err != nil {
		return err
	}
	t := s.loadTopology()
	for _, x := range []struct {
		e          *comboEnd
		role, name string
	}{{&req.Iran, "iran", "ایران"}, {&req.Kharej, "kharej", "خارج"}} {
		e := x.e
		e.IP = strings.TrimSpace(e.IP)
		if e.ID == "" {
			for _, n := range t.Nodes {
				if n.Kind == x.role && n.IP == e.IP && n.State == "ready" && e.Password == "" && strings.TrimSpace(e.Key) == "" {
					e.ID = n.ID
				}
			}
		}
		if e.ID != "" {
			n, ok := nodeByID(t, e.ID)
			if !ok {
				return fmt.Errorf("سرور %s پیدا نشد؛ صفحه را تازه کنید", x.name)
			}
			if n.Kind != "self" && n.Kind != x.role {
				return fmt.Errorf("سرور «%s» از نوع %s نیست", nodeName(n), x.name)
			}
			if n.Kind == "self" {
				if err := takeSelfRole(&t, x.role); err != nil {
					return err
				}
			}
			if _, err := s.endOf(t, e.ID); err != nil {
				return err
			}
			continue
		}
		switch {
		case !validHost(e.IP):
			return fmt.Errorf("IP سرور %s معتبر نیست", x.name)
		case e.Password == "" && strings.TrimSpace(e.Key) == "":
			return fmt.Errorf("رمز یا کلید SSH سرور %s را وارد کنید", x.name)
		case e.SSHPort < 0 || e.SSHPort > 65535 || len(e.SSHUser) > 32 || len(e.Label) > 40:
			return errors.New("پورت یا کاربر SSH معتبر نیست")
		}
	}
	if req.Iran.ID == req.Kharej.ID && req.Iran.ID != "" || req.Iran.ID == "" && req.Iran.IP == req.Kharej.IP {
		return errors.New("سرور ایران و خارج نمی‌توانند یکی باشند")
	}
	if req.Iran.ID != "" && req.Kharej.ID != "" {
		l.ID, l.A, l.B = "new", req.Iran.ID, req.Kharej.ID
		return addCombo(&t, l)
	}
	return nil
}

// takeSelfRole gives this server the role its first cable needs, and puts it
// on the map if the designer was never opened.
func takeSelfRole(t *topology, role string) error {
	if t.SelfRole != role {
		for _, l := range t.Links {
			if l.A == "self" || l.B == "self" {
				return fmt.Errorf("نقش این سرور در طراحی شبکه «%s» نیست و کابل دارد؛ آن را در طراحی شبکه درست کنید", map[string]string{"iran": "ایران", "kharej": "خارج"}[role])
			}
		}
		t.SelfRole = role
	}
	addSelf(t)
	return nil
}

func addSelf(t *topology) {
	if !slices.ContainsFunc(t.Nodes, func(n topoNode) bool { return n.Kind == "self" }) {
		host, _ := os.Hostname()
		t.Nodes = append([]topoNode{{ID: "self", Kind: "self", Label: host}}, t.Nodes...)
	}
}

// addCombo puts a combined cable on the map if it fits there.
func addCombo(t *topology, l topoLink) error {
	for _, x := range t.Links {
		if x.A == l.A && x.B == l.B || x.A == l.B && x.B == l.A {
			return errors.New("این دو سرور از قبل با هم تانل دارند؛ اول آن را حذف کنید")
		}
		if hasKernel(l) && hasKernel(x) && (x.A == l.B || x.B == l.B) {
			return errors.New("این سرور خارج از قبل یک تانل کرنلی دارد و فقط یکی می‌تواند داشته باشد؛ نوع دیگری را انتخاب کنید")
		}
	}
	t.Links = append(t.Links, l)
	if err := checkTopology(t); err != nil {
		return err
	}
	return cableClash(*t, l)
}

// installCombo sets up a new server and returns its id; the install's own steps
// show as the note of step i here.
func (s *panelServer) installCombo(run *comboRun, i int, role string, e comboEnd) (string, error) {
	fa := fleetAddReq{Label: e.Label, Kind: role, IP: e.IP, SSHPort: e.SSHPort, SSHUser: e.SSHUser, Password: e.Password, Key: e.Key}
	// the same server from an earlier try is set up again, not added twice
	for _, n := range s.loadTopology().Nodes {
		if n.Kind == role && n.IP == e.IP {
			fa.ID, fa.Label = n.ID, firstNonEmpty(e.Label, n.Label)
		}
	}
	node, tgt, useKey, job, _, err := s.registerServer(fa)
	if err != nil {
		run.end(i, "bad", err.Error())
		return "", err
	}
	job.onStep = func(name string) { run.end(i, "run", name) }
	s.installServer(node, tgt, useKey, false, false, job)
	v := job.view()
	_, _ = fmt.Fprintf(&run.log, "%s\n", v.Tail)
	if !v.OK {
		n, _ := nodeByID(s.loadTopology(), node.ID)
		err := errors.New(firstNonEmpty(n.Error, "نصب سرور ناموفق بود"))
		run.end(i, "bad", err.Error())
		return node.ID, err
	}
	run.end(i, "ok", node.IP)
	return node.ID, nil
}

func (s *panelServer) buildCombo(run *comboRun, req comboReq) {
	ctx, cancel := context.WithTimeout(context.Background(), comboTimeout)
	defer cancel()
	l, err := s.runCombo(ctx, run, req)
	if err == nil {
		// fresh samples first, or the page lists the new tunnel as missing until
		// the next ones; an unreachable server elsewhere must not hold it up
		sampled := make(chan struct{})
		go func() { s.fleetSample(); close(sampled) }()
		select {
		case <-sampled:
		case <-time.After(8 * time.Second):
		}
		run.finish(true)
		t := s.loadTopology()
		a, _ := nodeByID(t, l.A)
		b, _ := nodeByID(t, l.B)
		s.notify("🔌 تانل ترکیبی بین «" + nodeName(a) + "» و «" + nodeName(b) + "» ساخته شد")
		return
	}
	if l.ID != "" {
		// leave nothing half-built behind; the servers themselves stay
		i := run.begin("برگرداندن تغییرات روی دو سرور")
		uctx, ucancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer ucancel()
		t := s.loadTopology()
		cur, ok := linkByID(t, l.ID)
		var uerr error
		if ok {
			var res []stepResult
			res, uerr = s.unlink(uctx, t, cur)
			run.logSteps(res)
		}
		if uerr != nil {
			run.end(i, "warn", "پاک‌سازی کامل نشد: "+uerr.Error())
		} else {
			run.end(i, "ok", "")
		}
		run.mu.Lock()
		run.link = ""
		run.mu.Unlock()
	}
	run.finish(false)
	s.notify("⚠️ ساخت تانل ترکیبی ناموفق بود: " + err.Error())
}

func (run *comboRun) logSteps(res []stepResult) {
	for _, r := range res {
		_, _ = fmt.Fprintf(&run.log, "[%s]\n%s\n", r.Step, r.Output)
		if r.Error != "" {
			_, _ = fmt.Fprintf(&run.log, "%s\n", r.Error)
		}
	}
}

// runCombo builds the tunnel step by step. The cable it returns has an id once
// it is on the map, from when on a failure has something to undo.
func (s *panelServer) runCombo(ctx context.Context, run *comboRun, req comboReq) (topoLink, error) {
	// 1) new servers, both at once
	ids := [2]string{req.Iran.ID, req.Kharej.ID}
	var errs [2]error
	var wg sync.WaitGroup
	for k, e := range []comboEnd{req.Iran, req.Kharej} {
		if e.ID != "" {
			continue
		}
		i := run.begin([]string{"نصب و آماده‌سازی سرور ایران", "نصب و آماده‌سازی سرور خارج"}[k])
		wg.Add(1)
		go func() {
			defer wg.Done()
			ids[k], errs[k] = s.installCombo(run, i, []string{"iran", "kharej"}[k], e)
		}()
	}
	wg.Wait()
	run.mu.Lock()
	run.iran, run.kharej = ids[0], ids[1]
	run.mu.Unlock()
	if err := errors.Join(errs[:]...); err != nil {
		return topoLink{}, err
	}

	// 2) look at both, then put the cable on the map
	l := comboCable(req.Type, req.Ports, req.UDPPorts)
	l.A, l.B = ids[0], ids[1]
	i := run.begin("بررسی دو سرور و انتخاب تنظیمات")
	warn, iran, err := s.placeCombo(ctx, &l)
	if err != nil {
		run.end(i, "bad", err.Error())
		return topoLink{}, err
	}
	run.mu.Lock()
	run.link = l.ID
	run.mu.Unlock()
	if warn != "" {
		run.end(i, "warn", warn)
	} else {
		run.end(i, "ok", "")
	}

	// 3) the kernel tunnel the relay runs over
	if hasKernel(l) {
		i = run.begin("ساخت تانل " + modeName(l.Combo) + " بین دو سرور")
		t := s.loadTopology()
		var group []topoLink
		for _, x := range kernelGroup(t, l.A) {
			if x.Tunnel != "" { // not the designer's drafts
				group = append(group, x)
			}
		}
		res, err := s.applyKernel(ctx, t, l.A, group, l)
		run.logSteps(res)
		if err == nil {
			out, perr := runOut(ctx, iran.ex, fmt.Sprintf(`for i in 1 2 3 4 5 6; do ping -c 3 -i 0.3 -W 2 %s && exit 0; sleep 2; done; exit 1`, innerIP(l.Slot, false)))
			_, _ = fmt.Fprintf(&run.log, "%s\n", out)
			if perr != nil {
				err = fmt.Errorf("تانل %s ساخته شد ولی هیچ بسته‌ای از آن رد نشد؛ این پروتکل در مسیر بین دو سرور بسته است. نوع دیگری را امتحان کنید", modeName(l.Combo))
			}
		}
		if err != nil {
			run.end(i, "bad", err.Error())
			return l, err
		}
		run.end(i, "ok", "")
	}

	// 4) the relay on both servers
	i = run.begin("ساخت تانل معکوس روی هر دو سرور")
	t := s.loadTopology()
	cur, ok := linkByID(t, l.ID)
	if !ok {
		err = errors.New("این کابل پیدا نشد؛ صفحه را تازه کنید")
	} else {
		var res []stepResult
		res, err = s.applyDirect(ctx, t, cur)
		run.logSteps(res)
		if err != nil && len(res) > 0 {
			if out := strings.TrimSpace(res[len(res)-1].Output); out != "" {
				_, _ = fmt.Fprintf(&run.log, "%s\n", out)
			}
		}
	}
	if err != nil {
		run.end(i, "bad", err.Error())
		return l, err
	}
	run.end(i, "ok", "")

	// 5) does data really get through?
	i = run.begin("آزمایش عبور واقعی داده از تانل")
	state, note, err := testCombo(ctx, iran, l.Tunnel, &run.log)
	if err != nil {
		run.end(i, "bad", err.Error())
		return l, err
	}
	run.end(i, state, note)
	return l, nil
}

// placeCombo plans a cable from the state of its two servers and saves it with
// its tunnel's name and slot, so that it can be taken down from here on.
func (s *panelServer) placeCombo(ctx context.Context, l *topoLink) (warn string, iran fleetEnd, err error) {
	t := s.loadTopology()
	iran, err = s.endOf(t, l.A)
	if err != nil {
		return "", iran, err
	}
	kharej, err := s.endOf(t, l.B)
	if err != nil {
		return "", iran, err
	}
	if hasKernel(*l) && (net.ParseIP(iran.host).To4() == nil || net.ParseIP(kharej.host).To4() == nil) {
		return "", iran, errors.New("این نوع تانل به IPv4 هر دو سرور نیاز دارد")
	}
	var scans [2]serverScan
	var errs [2]error
	var wg sync.WaitGroup
	for k, e := range []fleetEnd{iran, kharej} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			scans[k], errs[k] = scanServer(ctx, e)
		}()
	}
	wg.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		return "", iran, err
	}
	hubHas := slices.ContainsFunc(kernelGroup(t, l.A), func(x topoLink) bool { return x.Tunnel != "" })
	if warn, err = planCombo(l, scans[0], scans[1], hubHas); err != nil {
		return "", iran, err
	}
	err = s.updateTopology(func(t *topology) error {
		for _, x := range []struct{ id, role string }{{l.A, "iran"}, {l.B, "kharej"}} {
			if x.id == "self" {
				if err := takeSelfRole(t, x.role); err != nil {
					return err
				}
			}
		}
		x := *l
		x.ID = "l" + randomToken(6)
		x.Tunnel = fleetTunnelName(x, iran.node, kharej.node)
		if hasKernel(x) {
			used := map[int]bool{}
			for _, k := range kernelGroup(*t, x.A) {
				used[k.Slot] = true
			}
			for x.Slot = 1; used[x.Slot]; x.Slot++ {
			}
			if x.Slot > 32 {
				return errors.New("بیش از ۳۲ سرور خارج روی یک سرور ایران ممکن نیست")
			}
		}
		if err := addCombo(t, x); err != nil {
			return err
		}
		*l = x
		return nil
	})
	return warn, iran, err
}

// testCombo pushes data through a tunnel from its Iran end and says what came
// of it. It gives the carriers up to 40 seconds to connect.
func testCombo(ctx context.Context, iran fleetEnd, name string, log interface{ Write([]byte) (int, error) }) (state, note string, err error) {
	out, err := runOut(ctx, iran.ex, `E=$((SECONDS+40))
while :; do
  R=$(curl -s -m 20 http://`+fleetStatsAddr(name)+`/probe)
  case "$R" in *'"ok":true'*|*unsupported*) break;; esac
  [ $SECONDS -ge $E ] && break
  sleep 2
done
echo "$R"`)
	_, _ = fmt.Fprintf(log, "%s\n", out)
	if err != nil {
		return "", "", fmt.Errorf("آزمایش تانل اجرا نشد: %w", err)
	}
	var d probeDoc
	if json.Unmarshal([]byte(out), &d) != nil {
		return "warn", "تانل روشن است ولی پاسخ آزمایش خوانده نشد؛ اتصال را خودتان امتحان کنید", nil
	}
	switch {
	case d.OK:
		return "ok", fmt.Sprintf("داده روی %d اتصال رفت و برگشت (%d میلی‌ثانیه)", d.Passed, d.Ms), nil
	case d.Error == errProbeUnsupported.Error():
		return "warn", "نسخهٔ سرور خارج آزمایش داده را پشتیبانی نمی‌کند؛ اتصال را خودتان امتحان کنید", nil
	case d.Carriers == 0:
		return "", "", errors.New("سرور خارج نتوانست به سرور ایران وصل شود؛ این نوع تانل در مسیر این دو سرور بسته است. نوع دیگری را امتحان کنید")
	case d.Passed > 0:
		return "warn", fmt.Sprintf("داده فقط روی %d اتصال از %d رد شد؛ مسیر ناپایدار است", d.Passed, d.Tried), nil
	}
	return "", "", errors.New("تانل وصل می‌شود ولی داده از آن رد نمی‌شود؛ فیلترینگ این مسیر آن را قطع می‌کند. نوع دیگری را امتحان کنید")
}
