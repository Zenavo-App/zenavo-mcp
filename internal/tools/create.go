package tools

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Zenavo-App/zenavo-mcp/internal/api"
)

type server struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"status_message"`
	Arch    string `json:"arch"`
}

// team finds a team by name or ID; without one, the key's only team.
func (t *Tools) team(ctx context.Context, ref string) (*team, error) {
	teams, err := t.teams(ctx)
	if err != nil {
		return nil, err
	}
	ref = strings.TrimSpace(ref)
	names := make([]string, 0, len(teams))
	for i, tm := range teams {
		if ref != "" && (tm.ID == ref || strings.EqualFold(tm.Name, ref)) || ref == "" && len(teams) == 1 {
			return &teams[i], nil
		}
		names = append(names, tm.Name)
	}
	if ref == "" {
		return nil, fmt.Errorf("say which team: %s", strings.Join(names, ", "))
	}
	return nil, fmt.Errorf("no team %q; the key can see: %s", ref, strings.Join(names, ", "))
}

func (t *Tools) servers(ctx context.Context, teamID string) ([]server, error) {
	var list []server
	err := t.client.Get(ctx, "/servers"+query("team_id", teamID), &list)
	return list, err
}

func (t *Tools) listServers(ctx context.Context, in struct {
	Team string `json:"team,omitempty" jsonschema:"the team (name or ID); may be empty when there is only one"`
}) (string, error) {
	tm, err := t.team(ctx, in.Team)
	if err != nil {
		return "", err
	}
	list, err := t.servers(ctx, tm.ID)
	if err != nil {
		return "", err
	}
	out := make([]map[string]any, 0, len(list))
	for _, s := range list {
		e := map[string]any{"id": s.ID, "name": s.Name, "status": s.Status, "arch": s.Arch}
		if s.Message != "" {
			e["message"] = s.Message
		}
		out = append(out, e)
	}
	res := map[string]any{"team": tm.Name, "servers": out}
	var free struct {
		Allowed bool             `json:"allowed"`
		Reason  string           `json:"reason"`
		Regions []map[string]any `json:"regions"`
		Project *struct {
			ID string `json:"id"`
		} `json:"project"`
		Limits map[string]any `json:"limits"`
	}
	// The free pool is an extra: a control plane without it still lists servers.
	if err := t.client.Get(ctx, "/free-hosting", &free); err == nil {
		room := slices.ContainsFunc(free.Regions, func(r map[string]any) bool { ok, _ := r["available"].(bool); return ok })
		f := map[string]any{"available": free.Allowed && free.Project == nil && room, "regions": free.Regions, "limits": free.Limits}
		if !free.Allowed {
			f["reason"] = free.Reason
		} else if free.Project != nil {
			f["reason"] = "the user already has their one free project (" + free.Project.ID + ")"
		} else if !room {
			f["reason"] = "no region has room right now"
		}
		res["free_project"] = f
	}
	return asJSON(res)
}

func (t *Tools) findTemplates(ctx context.Context, in struct {
	Query string `json:"query" jsonschema:"words to look for in the name, description or category"`
}) (string, error) {
	var list []struct {
		Code        string `json:"code"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Category    string `json:"category"`
		Source      string `json:"source"`
	}
	if err := t.client.Get(ctx, "/templates", &list); err != nil {
		return "", err
	}
	words := strings.Fields(strings.ToLower(in.Query))
	var out []map[string]string
	for _, x := range list {
		text := strings.ToLower(x.Code + " " + x.Name + " " + x.Description + " " + x.Category)
		if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(text, w) }) {
			out = append(out, map[string]string{"code": x.Code, "name": x.Name, "description": x.Description, "category": x.Category, "source": x.Source})
		}
		if len(out) == 20 {
			break
		}
	}
	if len(out) == 0 {
		return "No template matches.", nil
	}
	raw, err := asJSON(out)
	if err != nil {
		return "", err
	}
	// Community templates are written by other users.
	return fence("Templates (at most 20):", raw), nil
}

func (t *Tools) createProject(ctx context.Context, in struct {
	Name       string            `json:"name,omitempty" jsonschema:"the new project's name; required unless a template names it"`
	Team       string            `json:"team,omitempty" jsonschema:"the team (name or ID); may be empty when there is only one"`
	Server     string            `json:"server,omitempty" jsonschema:"the server (name or ID, from list_servers); may be empty when the team has only one"`
	FreeRegion string            `json:"free_region,omitempty" jsonschema:"instead of a server: a region ID from list_servers, for the user's one free project on Zenavo's shared servers"`
	Template   string            `json:"template,omitempty" jsonschema:"start from this template (a code from find_templates); without one the project is empty and add_service fills it"`
	Variables  map[string]string `json:"variables,omitempty" jsonschema:"values for the template's variables"`
}) (string, error) {
	name := strings.TrimSpace(in.Name)
	switch {
	case name == "" && in.Template == "":
		return "", fmt.Errorf("name the project")
	case name != "" && in.Template != "":
		return "", fmt.Errorf("a project made from a template takes the template's name; leave name empty")
	case in.Server != "" && in.FreeRegion != "":
		return "", fmt.Errorf("choose a server or a free region, not both")
	case in.Template != "" && in.FreeRegion != "":
		return "", fmt.Errorf("templates need a server of the team; a free project starts empty (add_service fills it)")
	}
	tm, err := t.team(ctx, in.Team)
	if err != nil {
		return "", err
	}
	place := map[string]any{"team_id": tm.ID}
	where := "the free region " + in.FreeRegion
	if in.FreeRegion != "" {
		place["free_region"] = in.FreeRegion
	} else {
		srv, err := t.pickServer(ctx, tm, in.Server)
		if err != nil {
			return "", err
		}
		place["server_id"], where = srv.ID, "server "+srv.Name
	}

	var p project
	if in.Template != "" {
		var draft struct {
			ID       string   `json:"draft_id"`
			Blockers []string `json:"blockers"`
		}
		if err := t.client.Post(ctx, "/imports/preview", map[string]any{"template": in.Template, "variables": in.Variables, "team_id": tm.ID}, &draft); err != nil {
			return "", err
		}
		if len(draft.Blockers) > 0 {
			return "", fmt.Errorf("nothing was created: the template cannot be deployed like this (%s). Ask the user for missing values and pass them in variables", strings.Join(draft.Blockers, "; "))
		}
		if err := t.client.Post(ctx, "/imports/"+api.P(draft.ID)+"/commit", map[string]any{"server_id": place["server_id"]}, &p); err != nil {
			return "", err
		}
	} else {
		place["manifest"] = map[string]any{"version": 1, "name": name, "services": []any{}}
		if err := t.client.Post(ctx, "/projects", place, &p); err != nil {
			return "", err
		}
	}
	next := "It is empty: add services with add_service, then deploy."
	if len(p.Services) > 0 {
		names := make([]string, 0, len(p.Services))
		for _, s := range p.Services {
			names = append(names, s.Name)
		}
		next = "Its services: " + strings.Join(names, ", ") + ". Nothing runs until you call deploy."
	}
	return fmt.Sprintf("Created project %s (%s) in team %s on %s. %s", p.Name, p.ID, tm.Name, where, next), nil
}

func (t *Tools) pickServer(ctx context.Context, tm *team, ref string) (*server, error) {
	list, err := t.servers(ctx, tm.ID)
	if err != nil {
		return nil, err
	}
	ref = strings.TrimSpace(ref)
	var found []server
	names := make([]string, 0, len(list))
	for _, s := range list {
		names = append(names, fmt.Sprintf("%s (%s)", s.Name, s.ID))
		if s.ID == ref {
			return &s, nil
		}
		if ref == "" || strings.EqualFold(s.Name, ref) {
			found = append(found, s)
		}
	}
	switch {
	case len(list) == 0:
		return nil, fmt.Errorf("team %s has no server. The user connects or buys one in the Zenavo console; list_servers also says whether a free project is possible", tm.Name)
	case len(found) == 1:
		return &found[0], nil
	case len(found) == 0:
		return nil, fmt.Errorf("no server %q in team %s; it has: %s", ref, tm.Name, strings.Join(names, ", "))
	}
	return nil, fmt.Errorf("say which server, by ID: %s", strings.Join(names, ", "))
}

var githubShorthand = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// gitURL expands owner/repo to its GitHub URL and refuses anything but a plain https address: credentials in a
// URL would be stored, and shown, as configuration.
func gitURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if githubShorthand.MatchString(s) {
		return "https://github.com/" + s, nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("git: use an https:// address without credentials, or owner/repo for GitHub")
	}
	return s, nil
}

// nameFrom suggests a service name from an image or repository.
func nameFrom(source string) string {
	s := strings.TrimSuffix(strings.TrimRight(source, "/"), ".git")
	s, _, _ = strings.Cut(s, "@")
	s = s[strings.LastIndex(s, "/")+1:]
	s, _, _ = strings.Cut(s, ":")
	return s
}

func (t *Tools) addService(ctx context.Context, in struct {
	Project    string            `json:"project" jsonschema:"the project's name or ID"`
	Name       string            `json:"name,omitempty" jsonschema:"the service's name; from the source when empty"`
	Image      string            `json:"image,omitempty" jsonschema:"source: a Docker image, such as nginx:1.29"`
	Git        string            `json:"git,omitempty" jsonschema:"source: a Git repository, https:// or owner/repo on GitHub. A private one needs the team's GitHub connection, made in the console"`
	Database   string            `json:"database,omitempty" jsonschema:"source: a database, kind or kind:version. Kinds: postgresql, mysql, mariadb, mongodb, redis, valkey"`
	Branch     string            `json:"branch,omitempty" jsonschema:"for git: the branch or tag; the default branch when empty"`
	Root       string            `json:"root,omitempty" jsonschema:"for git: the directory that holds the service"`
	Dockerfile string            `json:"dockerfile,omitempty" jsonschema:"for git: the Dockerfile's path in that directory; without a Dockerfile the build is detected"`
	Target     string            `json:"target,omitempty" jsonschema:"for git: the stage of a multi-stage Dockerfile to build, as docker build --target; the last stage when empty"`
	Port       int               `json:"port,omitempty" jsonschema:"the port the service listens on for HTTP; detected when empty and possible"`
	Volume     string            `json:"volume,omitempty" jsonschema:"for image and git: an absolute path in the container whose files must be kept"`
	Env        map[string]string `json:"env,omitempty" jsonschema:"environment variables; not for secrets. ${NAME} references another variable, such as ${POSTGRESQL_CONNECTION_STRING}"`
	Generate   []string          `json:"generate_secrets,omitempty" jsonschema:"names of variables that get one random password made by Zenavo, which you never see"`
}) (string, error) {
	given := 0
	for _, s := range []string{in.Image, in.Git, in.Database} {
		if s != "" {
			given++
		}
	}
	switch {
	case given != 1:
		return "", fmt.Errorf("give one source: image, git or database")
	case in.Git == "" && in.Branch+in.Root+in.Dockerfile+in.Target != "":
		return "", fmt.Errorf("branch, root, dockerfile and target apply to git")
	case in.Database != "" && (in.Port != 0 || in.Volume != ""):
		return "", fmt.Errorf("a database comes with its port and volume")
	case in.Port < 0 || in.Port > 65535:
		return "", fmt.Errorf("port must be between 1 and 65535")
	case in.Volume != "" && (!strings.HasPrefix(in.Volume, "/") || path.Clean(in.Volume) == "/"):
		return "", fmt.Errorf("volume must be an absolute path other than /")
	}
	env := map[string]any{}
	for k, v := range in.Env {
		env[k] = v
	}
	for _, k := range in.Generate {
		if _, dup := env[k]; dup {
			return "", fmt.Errorf("%s is in both env and generate_secrets", k)
		}
		env[k] = generatedPassword
	}
	for k := range env {
		if !envName.MatchString(k) {
			return "", fmt.Errorf("%q is not a valid variable name", k)
		}
	}
	var db *dbKind
	version, base := "", ""
	var err error
	if in.Database != "" {
		if db, version, err = parseDatabase(in.Database); err != nil {
			return "", err
		}
		base = db.kind
	}
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}

	src, ports, note := map[string]any{}, []any{}, ""
	switch {
	case in.Image != "":
		src["image"], base = in.Image, nameFrom(in.Image)
		if in.Port == 0 {
			ports = t.imagePorts(ctx, p.TeamID, in.Image)
		}
	case in.Git != "":
		repo, err := gitURL(in.Git)
		if err != nil {
			return "", err
		}
		base = nameFrom(repo)
		branch := strings.TrimSpace(in.Branch)
		if branch == "" {
			if branch, err = t.defaultBranch(ctx, p.TeamID, repo); err != nil {
				return "", err
			}
		}
		root, file := strings.Trim(in.Root, "/"), in.Dockerfile
		if root == "" {
			root = "."
		}
		if file == "" {
			file = "Dockerfile"
		}
		src = map[string]any{"git": repo, "ref": branch, "context": root, "dockerfile": file, "auto_deploy": false}
		if in.Target != "" {
			src["target"] = in.Target
		}
		if in.Port == 0 {
			ports, note = t.gitPort(ctx, p.TeamID, src, base)
		}
	}
	if in.Port != 0 {
		ports = []any{httpPortSpec(in.Port)}
	}

	var name, hostname string
	add := func(m *manifestDoc) error {
		list, _ := m.Manifest["services"].([]any)
		names, hosts := map[string]bool{}, map[string]bool{}
		for _, raw := range list {
			s, _ := raw.(map[string]any)
			n, _ := s["name"].(string)
			id, _ := s["id"].(string)
			h, _ := s["hostname"].(string)
			names[strings.ToLower(n)], hosts[id], hosts[h] = true, true, true
		}
		if name = strings.TrimSpace(in.Name); name == "" {
			name = unique(base, func(s string) bool { return names[strings.ToLower(s)] })
		} else if names[strings.ToLower(name)] {
			return fmt.Errorf("the project already has a service named %q", name)
		}
		hostname = unique(hostFor(name), func(s string) bool { return hosts[s] })
		// Without an ID the control plane gives the service one that no removed service had.
		svc := map[string]any{"name": name, "hostname": hostname, "source": src, "ports": ports}
		if in.Volume != "" {
			svc["volumes"] = []any{map[string]any{"id": "data", "path": path.Clean(in.Volume)}}
		}
		merged := map[string]any{}
		if db != nil {
			for k, v := range db.build(hostname, version) {
				svc[k] = v
			}
			merged, _ = svc["env"].(map[string]any)
		}
		for k, v := range env {
			if _, taken := merged[k]; taken {
				return fmt.Errorf("%s is set by the %s service itself", k, db.kind)
			}
			merged[k] = v
		}
		svc["env"] = merged
		m.Manifest["services"] = append(list, svc)
		return nil
	}
	if err := t.editManifest(ctx, p, add); err != nil {
		return "", err
	}

	msg := fmt.Sprintf("Added %s to %s; the project's other services reach it at %s.zenavo.internal.", name, p.Name, hostname)
	if db != nil {
		prefix := envPrefix.ReplaceAllString(strings.ToUpper(hostname), "_")
		msg += fmt.Sprintf(" They can use ${%s_CONNECTION_STRING}, ${%s_HOST} and ${%s_PORT}.", prefix, prefix, prefix)
	} else if len(ports) == 0 {
		msg += " No port is known, so it cannot have a domain yet."
	}
	if note != "" {
		msg += " " + note
	}
	return msg + " Nothing runs until you call deploy.", nil
}

func httpPortSpec(n int) map[string]any {
	return map[string]any{"id": "web", "port": n, "type": "HTTP"}
}

// nonHTTP are well-known ports of protocols other than HTTP, which default to TCP (as in the console).
var nonHTTP = map[int]bool{21: true, 22: true, 25: true, 53: true, 110: true, 143: true, 465: true, 587: true, 993: true,
	995: true, 1433: true, 1521: true, 1883: true, 2181: true, 3306: true, 4222: true, 5432: true, 5672: true, 6379: true,
	6380: true, 8883: true, 9042: true, 9092: true, 11211: true, 27017: true}

// imagePorts asks which ports the image declares. Failing that, the service starts without one.
func (t *Tools) imagePorts(ctx context.Context, teamID, image string) []any {
	var r struct {
		Ports []struct {
			Port     int    `json:"port"`
			Protocol string `json:"protocol"`
		} `json:"ports"`
	}
	out := []any{}
	if t.client.Get(ctx, "/images/ports"+query("team_id", teamID, "image", image), &r) != nil {
		return out
	}
	web := false
	for _, p := range r.Ports {
		spec := map[string]any{"id": fmt.Sprintf("port%d", p.Port), "port": p.Port, "type": "TCP"}
		switch {
		case p.Protocol == "udp":
			spec["type"], spec["id"] = "UDP", fmt.Sprintf("udp%d", p.Port)
		case !nonHTTP[p.Port]:
			spec["type"] = "HTTP"
			if !web {
				spec["id"], web = "web", true
			}
		}
		out = append(out, spec)
	}
	return out
}

// defaultBranch finds a repository's default branch: from the team's GitHub connection, which also knows private
// ones, or by asking the repository, which needs more than the Deploy permission.
func (t *Tools) defaultBranch(ctx context.Context, teamID, repo string) (string, error) {
	var repos []struct {
		URL    string `json:"url"`
		Branch string `json:"default_branch"`
	}
	if t.client.Get(ctx, "/github/repos"+query("team_id", teamID), &repos) == nil {
		for _, r := range repos {
			if strings.EqualFold(r.URL, strings.TrimSuffix(repo, ".git")) && r.Branch != "" {
				return r.Branch, nil
			}
		}
	}
	var refs struct {
		Branch string `json:"default_branch"`
	}
	if err := t.client.Post(ctx, "/git/refs", map[string]string{"url": repo}, &refs); err != nil {
		return "", fmt.Errorf("could not find the repository's default branch (%w); pass branch. A private repository also needs the team's GitHub connection, which the user makes in the console", err)
	}
	if refs.Branch == "" {
		return "", fmt.Errorf("the repository names no default branch; pass branch")
	}
	return refs.Branch, nil
}

// gitPort reads the port from the build plan. Images built without a Dockerfile listen on 8080.
func (t *Tools) gitPort(ctx context.Context, teamID string, src map[string]any, name string) ([]any, string) {
	var plan struct {
		Dockerfile bool `json:"dockerfile"`
		Items      []struct {
			Key   string `json:"key"`
			Value any    `json:"value"`
		} `json:"items"`
	}
	body := map[string]any{"team_id": teamID, "url": src["git"], "ref": src["ref"], "context": src["context"], "dockerfile": src["dockerfile"], "service": name}
	if target := src["target"]; target != nil { // left out otherwise: an older control plane does not know it
		body["target"] = target
	}
	if err := t.client.Post(ctx, "/git/plan", body, &plan); err != nil {
		return []any{}, fmt.Sprintf("Its port could not be detected (%v): if it serves HTTP, the user can add the port in the console.", err)
	}
	for _, it := range plan.Items {
		if it.Key == "port" {
			if n, err := strconv.Atoi(fmt.Sprint(it.Value)); err == nil && n > 0 && n <= 65535 {
				return []any{httpPortSpec(n)}, fmt.Sprintf("Detected HTTP port %d.", n)
			}
		}
	}
	if !plan.Dockerfile {
		return []any{httpPortSpec(8080)}, "It listens on HTTP port 8080."
	}
	return []any{}, ""
}

// unique returns base, or base-2, base-3, … when taken.
func unique(base string, taken func(string) bool) string {
	name := base
	for n := 2; taken(name); n++ {
		name = fmt.Sprintf("%s-%d", base, n)
	}
	return name
}

var nonWord = regexp.MustCompile(`[^a-z0-9]+`)

// hostFor makes a private hostname from a display name: lowercase words with dashes, starting with a letter.
func hostFor(name string) string {
	h := strings.TrimLeft(nonWord.ReplaceAllString(strings.ToLower(name), "-"), "-0123456789")
	if len(h) > 40 {
		h = h[:40]
	}
	if h = strings.TrimRight(h, "-"); h == "" {
		return "service"
	}
	return h
}
