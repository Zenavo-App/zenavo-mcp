package tools

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Zenavo-App/zenavo-mcp/internal/api"
)

// query builds a query string from the non-empty values.
func query(kv ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			v.Set(kv[i], kv[i+1])
		}
	}
	if len(v) == 0 {
		return ""
	}
	return "?" + v.Encode()
}

// timeArg reads a time given as RFC 3339 or as an age such as 30m, 6h or 2d, and returns RFC 3339.
func timeArg(name, v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	if _, err := time.Parse(time.RFC3339, v); err == nil {
		return v, nil
	}
	if days, ok := strings.CutSuffix(v, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n > 0 && n <= 3650 {
			return time.Now().UTC().AddDate(0, 0, -n).Format(time.RFC3339), nil
		}
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return time.Now().UTC().Add(-d).Format(time.RFC3339), nil
	}
	return "", fmt.Errorf("%s: use an age such as 30m, 6h or 2d, or a time such as 2026-10-19T08:00:00Z", name)
}

func (t *Tools) searchLogs(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Service string `json:"service,omitempty" jsonschema:"only this service (name or ID); all services when empty, which needs a plan with log search"`
	Contain string `json:"contains,omitempty" jsonschema:"only lines containing this text (case-insensitive, at most 200 characters)"`
	Since   string `json:"since,omitempty" jsonschema:"start: an age such as 30m, 6h or 2d, or an RFC 3339 time (default 1h)"`
	Until   string `json:"until,omitempty" jsonschema:"end, in the same forms (default now)"`
	Limit   int    `json:"limit,omitempty" jsonschema:"how many lines (1 to 200, default 100)"`
	Cursor  string `json:"cursor,omitempty" jsonschema:"continue an earlier search: its next cursor, with the other arguments unchanged"`
}) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	from, err := timeArg("since", in.Since)
	if err != nil {
		return "", err
	}
	to, err := timeArg("until", in.Until)
	if err != nil {
		return "", err
	}
	path, where := "/projects/"+api.P(p.ID)+"/log-search", p.Name
	if in.Service != "" {
		s, err := p.service(in.Service)
		if err != nil {
			return "", err
		}
		path, where = "/projects/"+api.P(p.ID)+"/logs/"+api.P(s.key())+"/history", p.Name+"/"+s.Name
	}
	var out struct {
		Lines []struct {
			TS      string `json:"ts"`
			Text    string `json:"text"`
			Service string `json:"service"`
			Kind    string `json:"kind"`
			Reason  string `json:"reason"`
		} `json:"lines"`
		Next           string            `json:"next"`
		From           string            `json:"from"`
		To             string            `json:"to"`
		RetentionHours int               `json:"retention_hours"`
		Services       map[string]string `json:"services"`
	}
	limit := clamp(in.Limit, 100, maxLogLines)
	if err := t.client.Get(ctx, path+query("q", in.Contain, "from", from, "to", to, "limit", strconv.Itoa(limit), "cursor", in.Cursor), &out); err != nil {
		return "", err
	}
	note := fmt.Sprintf("%s to %s; logs are kept for %d hours.", out.From, out.To, out.RetentionHours)
	if out.Next != "" {
		note += fmt.Sprintf(" There may be newer lines: narrow the range, or continue with cursor=%q.", out.Next)
	}
	if len(out.Lines) == 0 {
		return fmt.Sprintf("No stored log lines of %s match. Searched %s", where, note), nil
	}
	var b strings.Builder
	for _, l := range out.Lines {
		b.WriteString(l.TS + " ")
		if name := out.Services[l.Service]; name != "" {
			b.WriteString("[" + name + "] ")
		}
		if l.Kind == "event" {
			b.WriteString("(platform event " + l.Reason + ") ")
		}
		text, cut := l.Text, false
		if len(text) > maxLineBytes {
			text, cut = strings.ToValidUTF8(text[:maxLineBytes], ""), true
		}
		b.WriteString(strings.TrimRight(text, "\n"))
		if cut {
			b.WriteString("… (line cut)")
		}
		b.WriteString("\n")
	}
	return note + "\n\n" + fence("Stored logs of "+where+" (oldest first):", b.String()), nil
}

// maxLineBytes keeps one huge log line (a JSON dump, a stack trace) from filling the model's context.
const maxLineBytes = 2000

func clamp(n, fallback, most int) int {
	if n <= 0 {
		n = fallback
	}
	return min(n, most)
}

func (t *Tools) listRequests(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Service string `json:"service,omitempty" jsonschema:"only this service (name or ID)"`
	Status  string `json:"status,omitempty" jsonschema:"only this status: a code such as 404 or a class such as 5xx"`
	Path    string `json:"path,omitempty" jsonschema:"only paths containing this, such as /api"`
	Before  string `json:"before,omitempty" jsonschema:"only requests before this RFC 3339 time, to page back"`
	Limit   int    `json:"limit,omitempty" jsonschema:"how many (1 to 100, default 50)"`
}) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	service := ""
	if in.Service != "" {
		s, err := p.service(in.Service)
		if err != nil {
			return "", err
		}
		service = s.key()
	}
	var out struct {
		Available bool   `json:"available"`
		Reason    string `json:"reason"`
		More      bool   `json:"more"`
		Requests  []struct {
			Time        string  `json:"time"`
			ServiceName string  `json:"service_name"`
			Method      string  `json:"method"`
			Host        string  `json:"host"`
			Path        string  `json:"path"`
			Status      int     `json:"status"`
			DurationMS  float64 `json:"duration_ms"`
		} `json:"requests"`
	}
	if err := t.client.Get(ctx, "/projects/"+api.P(p.ID)+"/requests"+query("service", service, "status", in.Status, "path", in.Path,
		"before", in.Before, "limit", strconv.Itoa(clamp(in.Limit, 50, 100))), &out); err != nil {
		return "", err
	}
	if !out.Available {
		why := "its agent is missing or too old"
		if out.Reason == "setup" {
			why = "its setup is older than the request log; running setup again in the console adds it"
		}
		return "The server cannot report HTTP requests: " + why + ".", nil
	}
	if len(out.Requests) == 0 {
		return "No matching HTTP requests in the server's log.", nil
	}
	// Visitors' addresses and user agents are left out: they are personal data the agent does not need.
	var b strings.Builder
	for _, r := range out.Requests {
		fmt.Fprintf(&b, "%s %d %s %s%s %.0fms [%s]\n", r.Time, r.Status, r.Method, r.Host, r.Path, r.DurationMS, r.ServiceName)
	}
	text := fence(fmt.Sprintf("HTTP requests of %s (newest first):", p.Name), b.String())
	if out.More {
		text += fmt.Sprintf("\n\nOlder requests match too: call again with before=%q.", out.Requests[len(out.Requests)-1].Time)
	}
	return text, nil
}

func (t *Tools) getUsage(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Service string `json:"service" jsonschema:"the service's name or ID"`
	Hours   int    `json:"hours,omitempty" jsonschema:"how far back (default 12; the plan limits how long usage is kept)"`
}) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	s, err := p.service(in.Service)
	if err != nil {
		return "", err
	}
	hours := ""
	if in.Hours > 0 {
		hours = strconv.Itoa(in.Hours)
	}
	var out struct {
		Hours  int          `json:"hours"`
		Points [][3]float64 `json:"points"` // time, CPU in millicores, memory in bytes
	}
	if err := t.client.Get(ctx, "/projects/"+api.P(p.ID)+"/services/"+api.P(s.key())+"/usage"+query("hours", hours), &out); err != nil {
		return "", err
	}
	if len(out.Points) == 0 {
		return fmt.Sprintf("No usage recorded for %s/%s in the last %d hours.", p.Name, s.Name, out.Hours), nil
	}
	const mb = 1 << 20
	stat := func(i int, unit float64) map[string]any {
		sum, peak := 0.0, out.Points[0]
		for _, pt := range out.Points {
			sum += pt[i]
			if pt[i] > peak[i] {
				peak = pt
			}
		}
		return map[string]any{"average": math.Round(sum / float64(len(out.Points)) / unit), "peak": math.Round(peak[i] / unit),
			"peak_at": when(peak[0]), "latest": math.Round(out.Points[len(out.Points)-1][i] / unit)}
	}
	// At most 24 evenly spaced points: enough to see a leak or a spike without flooding the context.
	step := (len(out.Points) + 23) / 24
	var series []map[string]any
	for i := 0; i < len(out.Points); i += step {
		pt := out.Points[i]
		series = append(series, map[string]any{"at": when(pt[0]), "cpu_millicores": math.Round(pt[1]), "memory_mb": math.Round(pt[2] / mb)})
	}
	return asJSON(map[string]any{"service": p.Name + "/" + s.Name, "hours": out.Hours, "cpu_millicores": stat(1, 1), "memory_mb": stat(2, mb), "samples": series})
}

func (t *Tools) checkDomain(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Domain  string `json:"domain" jsonschema:"a custom domain such as app.example.com"`
}) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	var out struct {
		Domain   string         `json:"domain"`
		Status   string         `json:"status"`
		A        []string       `json:"a"`
		AAAA     []string       `json:"aaaa"`
		CNAME    string         `json:"cname"`
		Record   map[string]any `json:"record"`
		Zone     string         `json:"zone"`
		Provider string         `json:"provider"`
	}
	if err := t.client.Get(ctx, "/projects/"+api.P(p.ID)+"/domains/check"+query("domain", in.Domain), &out); err != nil {
		return "", err
	}
	meaning := map[string]string{
		"ok":        "It points to the project's server.",
		"elsewhere": "It resolves, but not (only) to the project's server. The user must set the record below at their DNS provider.",
		"proxied":   "Cloudflare's proxy answers, so where it leads cannot be seen.",
		"missing":   "It has no DNS record yet. The user must add the record below at their DNS provider.",
	}[out.Status]
	res := map[string]any{"domain": out.Domain, "status": out.Status, "meaning": meaning, "resolves_to": append(out.A, out.AAAA...)}
	if out.Status != "ok" {
		res["record_to_set"] = out.Record
	}
	for k, v := range map[string]string{"cname": out.CNAME, "zone": out.Zone, "dns_provider": out.Provider} {
		if v != "" {
			res[k] = v
		}
	}
	return asJSON(res)
}

// httpPort picks the service's port with this ID or number, or its first HTTP port.
func (s *service) httpPort(ref string) (*port, error) {
	var ids []string
	for i := range s.Ports {
		pt := &s.Ports[i]
		if !pt.http() {
			continue
		}
		if ref == "" || pt.ID == ref || strconv.Itoa(pt.Port) == ref {
			return pt, nil
		}
		ids = append(ids, fmt.Sprintf("%s (%d)", pt.ID, pt.Port))
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("%s has no HTTP port, and domains need one", s.Name)
	}
	return nil, fmt.Errorf("%s has no HTTP port %q; it has: %s", s.Name, ref, strings.Join(ids, ", "))
}

func (t *Tools) addDomain(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Service string `json:"service" jsonschema:"the service's name or ID"`
	Domain  string `json:"domain" jsonschema:"a name without dots, such as my-shop, for a free generated domain (3 to 40 lowercase letters, digits and dashes); or a full domain the user owns, such as shop.example.com"`
	Port    string `json:"port,omitempty" jsonschema:"the HTTP port's ID or number; the first HTTP port when empty"`
	Apply   bool   `json:"apply,omitempty" jsonschema:"put it into effect now. Without other changes this only updates the routes; a service that is not deployed yet, or whose ports changed, is deployed"`
}) (string, error) {
	domain := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(in.Domain)), ".")
	if domain == "" || strings.ContainsAny(domain, "/: ") {
		return "", fmt.Errorf("give a name such as my-shop or a domain such as shop.example.com, without https:// or a path")
	}
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	s, err := p.service(in.Service)
	if err != nil {
		return "", err
	}
	pt, err := s.httpPort(in.Port)
	if err != nil {
		return "", err
	}
	base := "/projects/" + api.P(p.ID) + "/services/" + api.P(s.key()) + "/domains"
	msg := ""
	if !strings.Contains(domain, ".") {
		var saved project
		if err := t.client.Post(ctx, base, map[string]string{"name": domain, "port_id": pt.ID}, &saved); err != nil {
			return "", err
		}
		if now, err := saved.service(s.key()); err == nil {
			for _, x := range now.Ports {
				for _, d := range x.allDomains() {
					if x.ID == pt.ID && strings.HasPrefix(d, domain+".") {
						domain = d
					}
				}
			}
		}
		msg = fmt.Sprintf("Added https://%s to %s/%s.", domain, p.Name, s.Name)
	} else {
		if err := t.editService(ctx, p, s, func(svc map[string]any) error { return addRawDomain(svc, pt, domain) }); err != nil {
			return "", err
		}
		msg = fmt.Sprintf("Added https://%s to %s/%s. Its DNS must point to the project's server: check_domain says which record the user has to set.", domain, p.Name, s.Name)
	}
	if !in.Apply {
		return msg + " It takes effect on the next deploy, which deploy starts.", nil
	}
	var out struct {
		queued
		Mode string `json:"mode"`
	}
	if err := t.client.Post(ctx, base+"/apply", nil, &out); err != nil {
		return "", fmt.Errorf("%s But it could not be put into effect: %w", msg, t.explain(err))
	}
	if out.ID == "" {
		return msg + " It is in effect.", nil
	}
	return fmt.Sprintf("%s Putting it into effect as job %s; follow it with get_job.", msg, out.ID), nil
}

// addRawDomain adds domain to the port in a service's configuration, after the domains it has.
func addRawDomain(svc map[string]any, pt *port, domain string) error {
	ports, _ := svc["ports"].([]any)
	for _, raw := range ports {
		m, ok := raw.(map[string]any)
		if id, _ := m["id"].(string); !ok || id != pt.ID {
			continue
		}
		first, _ := m["domain"].(string)
		if first == "" {
			m["domain"] = domain
			return nil
		}
		more, _ := m["domains"].([]any)
		if strings.EqualFold(first, domain) || slices.ContainsFunc(more, func(d any) bool { s, _ := d.(string); return strings.EqualFold(s, domain) }) {
			return fmt.Errorf("the service already has the domain %s", domain)
		}
		m["domains"] = append(more, domain)
		return nil
	}
	return fmt.Errorf("port %s is not in the project's configuration", pt.ID)
}

// backups is a service's backups as the API lists them.
type backups struct {
	Engines   []string `json:"engines"`
	Retention int      `json:"retention_days"`
	Schedule  *struct {
		Engine    string  `json:"engine"`
		Hour      int     `json:"hour"`
		LastRun   *string `json:"last_run"`
		LastError string  `json:"last_error"`
	} `json:"schedule"`
	Backups []struct {
		ID        string  `json:"id"`
		Engine    string  `json:"engine"`
		Size      int64   `json:"size"`
		Created   float64 `json:"created"`
		Automatic bool    `json:"automatic"`
		Offsite   *string `json:"offsite"`
	} `json:"backups"`
}

func (t *Tools) serviceBackups(ctx context.Context, p *project, s *service) (*backups, error) {
	var out backups
	err := t.client.Get(ctx, "/projects/"+api.P(p.ID)+"/services/"+api.P(s.key())+"/backups", &out)
	return &out, err
}

func (t *Tools) listBackups(ctx context.Context, in serviceIn) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	s, err := p.service(in.Service)
	if err != nil {
		return "", err
	}
	b, err := t.serviceBackups(ctx, p, s)
	if err != nil {
		return "", err
	}
	if len(b.Engines) == 0 && len(b.Backups) == 0 {
		return fmt.Sprintf("%s/%s has no database or volume to back up.", p.Name, s.Name), nil
	}
	out := map[string]any{"can_back_up": b.Engines, "schedule": "none"}
	if sc := b.Schedule; sc != nil {
		e := map[string]any{"what": sc.Engine, "daily_at_hour": sc.Hour, "kept_days": b.Retention}
		if sc.LastRun != nil {
			e["last_run"] = *sc.LastRun
		}
		if sc.LastError != "" {
			e["last_error"] = sc.LastError
		}
		out["schedule"] = e
	}
	const shown = 20
	list := make([]map[string]any, 0, shown)
	for _, x := range b.Backups[:min(len(b.Backups), shown)] {
		e := map[string]any{"id": x.ID, "what": x.Engine, "size_bytes": x.Size, "created": when(x.Created), "automatic": x.Automatic}
		if x.Offsite != nil {
			e["offsite"] = *x.Offsite
		}
		list = append(list, e)
	}
	out["backups"], out["total"] = list, len(b.Backups)
	return asJSON(out)
}

func (t *Tools) createBackup(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Service string `json:"service" jsonschema:"the service's name or ID"`
	What    string `json:"what,omitempty" jsonschema:"what to back up, from list_backups' can_back_up, such as postgres or volume:data; may be empty when there is only one"`
}) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	s, err := p.service(in.Service)
	if err != nil {
		return "", err
	}
	what := strings.TrimSpace(in.What)
	if what == "" {
		b, err := t.serviceBackups(ctx, p, s)
		if err != nil {
			return "", err
		}
		switch len(b.Engines) {
		case 0:
			return "", fmt.Errorf("%s/%s has no database or volume to back up", p.Name, s.Name)
		case 1:
			what = b.Engines[0]
		default:
			return "", fmt.Errorf("say what to back up: %s", strings.Join(b.Engines, ", "))
		}
	}
	var q queued
	if err := t.client.Post(ctx, "/projects/"+api.P(p.ID)+"/backups", map[string]string{"service": s.key(), "engine": what}, &q); err != nil {
		return "", err
	}
	return fmt.Sprintf("Backup of %s/%s (%s) queued as job %s. Follow it with get_job.", p.Name, s.Name, what, q.ID), nil
}

func (t *Tools) scheduleBackup(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Service string `json:"service" jsonschema:"the database service's name or ID"`
	Hour    int    `json:"hour_utc" jsonschema:"the hour of the day in UTC, 0 to 23; convert from the user's time zone and tell them both"`
}) (string, error) {
	if in.Hour < 0 || in.Hour > 23 {
		return "", errors.New("hour_utc must be from 0 to 23")
	}
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	s, err := p.service(in.Service)
	if err != nil {
		return "", err
	}
	path := "/projects/" + api.P(p.ID) + "/services/" + api.P(s.key()) + "/backups/schedule"
	if err := t.client.Do(ctx, http.MethodPut, path, map[string]any{"enabled": true, "hour": in.Hour}, nil); err != nil {
		return "", err
	}
	return fmt.Sprintf("Automatic backup of %s/%s is on: every day at %02d:00 UTC. Automatic backups are kept for a limited time; list_backups shows how long.", p.Name, s.Name, in.Hour), nil
}

func (t *Tools) cancelDeployment(ctx context.Context, in struct {
	Project    string `json:"project" jsonschema:"the project's name or ID"`
	Deployment string `json:"deployment" jsonschema:"the queued deployment's job ID"`
}) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(in.Deployment)
	if id == "" {
		return "", fmt.Errorf("name the deployment to cancel (its job ID)")
	}
	if err := t.client.Post(ctx, "/projects/"+api.P(p.ID)+"/deployments/"+api.P(id)+"/cancel", nil, nil); err != nil {
		return "", err
	}
	return fmt.Sprintf("Cancelled %s before it started; what runs now is unchanged.", id), nil
}

func (t *Tools) wakeProject(ctx context.Context, in projectIn) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	var out struct {
		Woken bool `json:"woken"`
	}
	if err := t.client.Post(ctx, "/projects/"+api.P(p.ID)+"/wake", nil, &out); err != nil {
		return "", err
	}
	if !out.Woken {
		return p.Name + " was not asleep.", nil
	}
	return "Waking " + p.Name + "; its services start within moments. get_project shows them coming up.", nil
}
