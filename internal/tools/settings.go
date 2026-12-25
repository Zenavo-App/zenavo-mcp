package tools

import (
	"context"
	"fmt"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Zenavo-App/zenavo-mcp/internal/api"
)

// find is t.project and p.service in one step, for tools that act on one service.
func (t *Tools) find(ctx context.Context, projectRef, serviceRef string) (*project, *service, error) {
	p, err := t.project(ctx, projectRef)
	if err != nil {
		return nil, nil, err
	}
	s, err := p.service(serviceRef)
	return p, s, err
}

// saved ends a change to a service's configuration: it deploys the service when asked to, or says that a deploy is needed.
func (t *Tools) saved(ctx context.Context, p *project, s *service, deploy bool, msg string) (string, error) {
	if !deploy {
		return msg + " It takes effect on the next deploy of this service.", nil
	}
	var q queued
	if err := t.client.Post(ctx, "/projects/"+api.P(p.ID)+"/services/"+api.P(s.key())+"/deploy", map[string]bool{}, &q); err != nil {
		return "", fmt.Errorf("%s But the deploy did not start: %w", msg, t.explain(err))
	}
	return fmt.Sprintf("%s Deploy queued as job %s; follow it with get_job.", msg, q.ID), nil
}

func (t *Tools) getServiceSettings(ctx context.Context, in serviceIn) (string, error) {
	p, s, err := t.find(ctx, in.Project, in.Service)
	if err != nil {
		return "", err
	}
	m, err := t.manifest(ctx, p.ID)
	if err != nil {
		return "", err
	}
	svc := m.service(s)
	if svc == nil {
		return "", fmt.Errorf("service %s is not in the project's configuration", s.Name)
	}
	out := map[string]any{"service": p.Name + "/" + s.Name}
	for _, k := range []string{"hostname", "entrypoint", "command", "healthcheck", "cpus", "memory_mb", "replicas", "crash_limit", "network", "security", "ports", "volumes"} {
		if v := svc[k]; v != nil {
			out[k] = v
		}
	}
	src, _ := svc["source"].(map[string]any)
	source := map[string]any{}
	keys := []string{"image"}
	if src["image"] == nil {
		keys = []string{"git", "ref", "context", "dockerfile", "auto_deploy", "watch_paths"}
	}
	for _, k := range keys {
		if v := src[k]; v != nil {
			source[k] = v
		}
	}
	// Values of build arguments and contents of files can hold secrets, like variables.
	if args, _ := src["build_args"].(map[string]any); len(args) > 0 {
		names := make([]string, 0, len(args))
		for k := range args {
			names = append(names, k)
		}
		sort.Strings(names)
		source["build_args"] = names
	}
	out["source"] = source
	var files []map[string]any
	list, _ := svc["configs"].([]any)
	for _, raw := range list {
		c, _ := raw.(map[string]any)
		content, _ := c["content"].(string)
		mode, _ := c["mode"].(float64)
		files = append(files, map[string]any{"path": c["path"], "bytes": len(content), "mode": fmt.Sprintf("%04o", int(mode)), "replaces_variables": c["envsubst"] == true})
	}
	if files != nil {
		out["config_files"] = files
	}
	return asJSON(out)
}

// resettable maps the settings update_service can return to their default to their manifest fields.
var resettable = map[string]string{"entrypoint": "entrypoint", "command": "command", "health_check": "healthcheck", "cpus": "cpus",
	"memory_mb": "memory_mb", "replicas": "replicas", "crash_limit": "crash_limit", "watch_paths": "watch_paths",
	"network": "network", "security": "security"}

type updateServiceIn struct {
	Project         string            `json:"project" jsonschema:"the project's name or ID"`
	Service         string            `json:"service" jsonschema:"the service's name or ID"`
	Branch          string            `json:"branch,omitempty" jsonschema:"for services built from Git: the branch or tag"`
	Root            string            `json:"root,omitempty" jsonschema:"for Git: the directory in the repository that holds the service (. for the top)"`
	Dockerfile      string            `json:"dockerfile,omitempty" jsonschema:"for Git: the Dockerfile's path in that directory"`
	WatchPaths      []string          `json:"watch_paths,omitempty" jsonschema:"for Git: only pushes that change these files deploy (gitignore syntax from the repository's top); replaces the list"`
	BuildArgs       map[string]string `json:"build_args,omitempty" jsonschema:"for Git: build arguments to add or change; values are not shown back"`
	RemoveBuildArgs []string          `json:"remove_build_args,omitempty" jsonschema:"names of build arguments to remove"`
	Entrypoint      []string          `json:"entrypoint,omitempty" jsonschema:"replaces the image's ENTRYPOINT, one item per argument"`
	Command         []string          `json:"command,omitempty" jsonschema:"replaces the image's CMD, one item per argument; it does not run in a shell: for && or variables use sh, -c and the line"`
	HealthPath      string            `json:"health_path,omitempty" jsonschema:"health check by HTTP: a path that answers 2xx or 3xx when the service is ready"`
	HealthPort      int               `json:"health_port,omitempty" jsonschema:"the port for health_path; the service's first port when empty"`
	HealthCommand   []string          `json:"health_command,omitempty" jsonschema:"health check by a command in the container instead, one item per argument; exit code 0 is healthy"`
	HealthOff       bool              `json:"health_off,omitempty" jsonschema:"turn the health check off"`
	HealthInterval  int               `json:"health_interval,omitempty" jsonschema:"seconds between checks"`
	HealthTimeout   int               `json:"health_timeout,omitempty" jsonschema:"seconds one check may take"`
	HealthRetries   int               `json:"health_retries,omitempty" jsonschema:"failed checks in a row before the service counts as unhealthy"`
	HealthStart     int               `json:"health_start_period,omitempty" jsonschema:"seconds the service gets to start before failures count"`
	CPUs            float64           `json:"cpus,omitempty" jsonschema:"CPU limit per replica in cores, such as 0.5"`
	MemoryMB        int               `json:"memory_mb,omitempty" jsonschema:"memory limit per replica in MB (32 or more); above it the service is stopped and restarted"`
	Replicas        int               `json:"replicas,omitempty" jsonschema:"number of instances, 1 to 20; a service with a volume runs only one"`
	CrashLimit      *int              `json:"crash_limit,omitempty" jsonschema:"crashes in a row before the service is suspended (default 5); -1 restarts forever, 0 suspends at the first"`
	Network         string            `json:"network,omitempty" jsonschema:"normal; outbound: reaches only the internet and accepts no connections; none: no network at all, DNS included. outbound and none need a service without ports, and a command as its health check"`
	RunAsUser       *int64            `json:"run_as_user,omitempty" jsonschema:"numeric user ID the container's processes run with, instead of the image's"`
	RunAsGroup      *int64            `json:"run_as_group,omitempty" jsonschema:"numeric group ID; needs run_as_user"`
	Groups          []int64           `json:"supplemental_groups,omitempty" jsonschema:"further numeric group IDs, for files and sockets on volumes shared with other services; replaces the list"`
	ReadOnlyRoot    *bool             `json:"read_only_root_filesystem,omitempty" jsonschema:"true: the container can write only to its volumes"`
	DropCaps        *bool             `json:"drop_capabilities,omitempty" jsonschema:"true: take every Linux capability away, so even root is held to file permissions"`
	NoEscalation    *bool             `json:"no_privilege_escalation,omitempty" jsonschema:"true: processes cannot gain privileges, such as through sudo"`
	Reset           []string          `json:"reset,omitempty" jsonschema:"settings to return to their default: entrypoint, command, health_check, cpus, memory_mb, replicas, crash_limit, watch_paths, network, security (all six container security settings)"`
	Deploy          bool              `json:"deploy,omitempty" jsonschema:"deploy the service right after saving, so the change takes effect now"`
}

// apply writes the given settings into a service's configuration and returns their names.
func (in *updateServiceIn) apply(svc map[string]any) ([]string, error) {
	var changed []string
	set := func(m map[string]any, key, name string, given bool, v any) {
		if given {
			m[key] = v
			changed = append(changed, name)
		}
	}
	src, _ := svc["source"].(map[string]any)
	if in.Branch+in.Root+in.Dockerfile != "" || len(in.WatchPaths)+len(in.BuildArgs)+len(in.RemoveBuildArgs) > 0 {
		if git, _ := src["git"].(string); git == "" {
			return nil, fmt.Errorf("branch, root, dockerfile, watch_paths and build arguments apply only to services built from a Git repository")
		}
	}
	set(src, "ref", "branch", in.Branch != "", in.Branch)
	set(src, "context", "root", in.Root != "", in.Root)
	set(src, "dockerfile", "dockerfile", in.Dockerfile != "", in.Dockerfile)
	set(src, "watch_paths", "watch_paths", len(in.WatchPaths) > 0, in.WatchPaths)
	if len(in.BuildArgs)+len(in.RemoveBuildArgs) > 0 {
		args, _ := src["build_args"].(map[string]any)
		if args == nil {
			args = map[string]any{}
		}
		for _, k := range in.RemoveBuildArgs {
			if _, ok := args[k]; !ok {
				return nil, fmt.Errorf("there is no build argument %s", k)
			}
			delete(args, k)
		}
		for k, v := range in.BuildArgs {
			args[k] = v
		}
		set(src, "build_args", "build_args", true, args)
	}
	set(svc, "entrypoint", "entrypoint", len(in.Entrypoint) > 0, in.Entrypoint)
	set(svc, "command", "command", len(in.Command) > 0, in.Command)
	set(svc, "cpus", "cpus", in.CPUs != 0, in.CPUs)
	set(svc, "memory_mb", "memory_mb", in.MemoryMB != 0, in.MemoryMB)
	set(svc, "replicas", "replicas", in.Replicas != 0, in.Replicas)
	set(svc, "crash_limit", "crash_limit", in.CrashLimit != nil, in.CrashLimit)

	set(svc, "network", "network", in.Network != "", in.Network)
	security, _ := svc["security"].(map[string]any)
	if security == nil {
		security = map[string]any{}
	}
	before := len(changed)
	set(security, "run_as_user", "run_as_user", in.RunAsUser != nil, in.RunAsUser)
	set(security, "run_as_group", "run_as_group", in.RunAsGroup != nil, in.RunAsGroup)
	set(security, "supplemental_groups", "supplemental_groups", len(in.Groups) > 0, in.Groups)
	set(security, "read_only_root_filesystem", "read_only_root_filesystem", in.ReadOnlyRoot != nil, in.ReadOnlyRoot)
	set(security, "drop_capabilities", "drop_capabilities", in.DropCaps != nil, in.DropCaps)
	set(security, "no_privilege_escalation", "no_privilege_escalation", in.NoEscalation != nil, in.NoEscalation)
	if len(changed) > before {
		if slices.Contains(in.Reset, "security") {
			return nil, fmt.Errorf("security is both set and reset")
		}
		svc["security"] = security
	}

	timing := map[string]int{"interval": in.HealthInterval, "timeout": in.HealthTimeout, "retries": in.HealthRetries, "start_period": in.HealthStart}
	timed := in.HealthInterval != 0 || in.HealthTimeout != 0 || in.HealthRetries != 0 || in.HealthStart != 0
	kinds := 0
	for _, given := range []bool{in.HealthPath != "", len(in.HealthCommand) > 0, in.HealthOff} {
		if given {
			kinds++
		}
	}
	if kinds > 1 {
		return nil, fmt.Errorf("choose one health check: health_path, health_command or health_off")
	}
	if in.HealthPort != 0 && in.HealthPath == "" {
		return nil, fmt.Errorf("health_port goes with health_path")
	}
	if kinds == 1 || timed {
		h, _ := svc["healthcheck"].(map[string]any)
		if h == nil {
			if kinds == 0 {
				return nil, fmt.Errorf("the service has no health check of its own: give health_path or health_command too")
			}
			h = map[string]any{}
		}
		switch {
		case in.HealthPath != "":
			check := map[string]any{"path": in.HealthPath}
			if in.HealthPort != 0 {
				check["port"] = in.HealthPort
			}
			h["http"], h["command"], h["disabled"] = check, nil, false
		case len(in.HealthCommand) > 0:
			h["http"], h["command"], h["disabled"] = nil, in.HealthCommand, false
		case in.HealthOff:
			h["disabled"] = true
		}
		for k, v := range timing {
			if v != 0 {
				h[k] = v
			}
		}
		set(svc, "healthcheck", "health_check", true, h)
	}

	for _, name := range in.Reset {
		field, ok := resettable[name]
		if !ok {
			return nil, fmt.Errorf("reset does not know %q", name)
		}
		if slices.Contains(changed, name) {
			return nil, fmt.Errorf("%s is both set and reset", name)
		}
		if field == "watch_paths" {
			delete(src, field)
		} else {
			delete(svc, field)
		}
		changed = append(changed, name+" (default)")
	}
	if len(changed) == 0 {
		return nil, fmt.Errorf("give at least one setting to change")
	}
	return changed, nil
}

func (t *Tools) updateService(ctx context.Context, in updateServiceIn) (string, error) {
	p, s, err := t.find(ctx, in.Project, in.Service)
	if err != nil {
		return "", err
	}
	var changed []string
	if err := t.editService(ctx, p, s, func(svc map[string]any) (err error) {
		changed, err = in.apply(svc)
		return err
	}); err != nil {
		return "", err
	}
	return t.saved(ctx, p, s, in.Deploy, fmt.Sprintf("Changed %s of %s/%s.", strings.Join(changed, ", "), p.Name, s.Name))
}

// findPort returns the index of the port with this ID or number in a service's configuration, or -1.
func findPort(ports []any, ref string) int {
	return slices.IndexFunc(ports, func(raw any) bool {
		m, _ := raw.(map[string]any)
		id, _ := m["id"].(string)
		n, _ := m["port"].(float64)
		return id == ref || strconv.Itoa(int(n)) == ref
	})
}

func (t *Tools) setPort(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Service string `json:"service" jsonschema:"the service's name or ID"`
	Port    int    `json:"port" jsonschema:"the port the service listens on in its container"`
	Type    string `json:"type,omitempty" jsonschema:"HTTP (can have domains), TCP or UDP; HTTP for a new port when empty"`
	Replace string `json:"replace,omitempty" jsonschema:"change this port (ID or number) instead of adding one; its domains stay"`
	Deploy  bool   `json:"deploy,omitempty" jsonschema:"deploy the service right after saving"`
}) (string, error) {
	kind := strings.ToUpper(strings.TrimSpace(in.Type))
	if in.Port < 1 || in.Port > 65535 {
		return "", fmt.Errorf("port must be between 1 and 65535")
	}
	if !slices.Contains([]string{"", "HTTP", "TCP", "UDP"}, kind) {
		return "", fmt.Errorf("type is HTTP, TCP or UDP")
	}
	p, s, err := t.find(ctx, in.Project, in.Service)
	if err != nil {
		return "", err
	}
	msg := ""
	if err := t.editService(ctx, p, s, func(svc map[string]any) error {
		ports, _ := svc["ports"].([]any)
		if in.Replace != "" {
			i := findPort(ports, in.Replace)
			if i < 0 {
				return fmt.Errorf("%s has no port %q", s.Name, in.Replace)
			}
			m := ports[i].(map[string]any)
			m["port"] = in.Port
			if kind != "" {
				m["type"] = kind
			}
			msg = fmt.Sprintf("Port %s of %s/%s is now %d (%v).", in.Replace, p.Name, s.Name, in.Port, m["type"])
			return nil
		}
		if kind == "" {
			kind = "HTTP"
		}
		base := map[string]string{"HTTP": "web", "TCP": fmt.Sprintf("port%d", in.Port), "UDP": fmt.Sprintf("udp%d", in.Port)}[kind]
		id := unique(base, func(s string) bool { return findPort(ports, s) >= 0 })
		svc["ports"] = append(ports, map[string]any{"id": id, "port": in.Port, "type": kind})
		msg = fmt.Sprintf("Added %s port %d (%s) to %s/%s.", kind, in.Port, id, p.Name, s.Name)
		return nil
	}); err != nil {
		return "", err
	}
	return t.saved(ctx, p, s, in.Deploy, msg)
}

func (t *Tools) removePort(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Service string `json:"service" jsonschema:"the service's name or ID"`
	Port    string `json:"port" jsonschema:"the port's ID or number"`
	Deploy  bool   `json:"deploy,omitempty" jsonschema:"deploy the service right after saving"`
}) (string, error) {
	p, s, err := t.find(ctx, in.Project, in.Service)
	if err != nil {
		return "", err
	}
	if err := t.editService(ctx, p, s, func(svc map[string]any) error {
		ports, _ := svc["ports"].([]any)
		i := findPort(ports, in.Port)
		if i < 0 {
			return fmt.Errorf("%s has no port %q", s.Name, in.Port)
		}
		if d, _ := ports[i].(map[string]any)["domain"].(string); d != "" {
			return fmt.Errorf("the port has domains (%s): remove them with remove_domain first", d)
		}
		svc["ports"] = slices.Delete(ports, i, i+1)
		return nil
	}); err != nil {
		return "", err
	}
	return t.saved(ctx, p, s, in.Deploy, fmt.Sprintf("Removed port %s from %s/%s.", in.Port, p.Name, s.Name))
}

func findConfig(files []any, file string) int {
	return slices.IndexFunc(files, func(raw any) bool {
		m, _ := raw.(map[string]any)
		return m["path"] == file
	})
}

func (t *Tools) setConfigFile(ctx context.Context, in struct {
	Project  string `json:"project" jsonschema:"the project's name or ID"`
	Service  string `json:"service" jsonschema:"the service's name or ID"`
	Path     string `json:"path" jsonschema:"the file's full path in the container, such as /etc/nginx/conf.d/default.conf"`
	Content  string `json:"content" jsonschema:"the whole file; it replaces what the file had. Keep secrets in variables and reference them as ${NAME}"`
	Mode     string `json:"mode,omitempty" jsonschema:"permissions in octal, such as 0644 (the default for a new file)"`
	Replaces *bool  `json:"replace_variables,omitempty" jsonschema:"whether ${NAME} in the content is replaced with the service's variables; false for a new file when empty"`
	Deploy   bool   `json:"deploy,omitempty" jsonschema:"deploy the service right after saving"`
}) (string, error) {
	file := path.Clean(in.Path)
	if !strings.HasPrefix(in.Path, "/") || file == "/" {
		return "", fmt.Errorf("path must be the file's absolute path in the container")
	}
	mode := int64(-1)
	if in.Mode != "" {
		var err error
		if mode, err = strconv.ParseInt(in.Mode, 8, 32); err != nil || mode < 0 || mode > 0o777 {
			return "", fmt.Errorf("mode must be octal, from 0000 to 0777")
		}
	}
	p, s, err := t.find(ctx, in.Project, in.Service)
	if err != nil {
		return "", err
	}
	verb := "Added"
	if err := t.editService(ctx, p, s, func(svc map[string]any) error {
		files, _ := svc["configs"].([]any)
		var c map[string]any
		if i := findConfig(files, file); i >= 0 {
			c, verb = files[i].(map[string]any), "Replaced"
		} else {
			c, verb = map[string]any{"path": file, "mode": 0o644, "envsubst": false}, "Added"
			svc["configs"] = append(files, c)
		}
		c["content"] = in.Content
		if mode >= 0 {
			c["mode"] = mode
		}
		if in.Replaces != nil {
			c["envsubst"] = *in.Replaces
		}
		return nil
	}); err != nil {
		return "", err
	}
	return t.saved(ctx, p, s, in.Deploy, fmt.Sprintf("%s the config file %s of %s/%s (%d bytes).", verb, file, p.Name, s.Name, len(in.Content)))
}

func (t *Tools) removeConfigFile(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Service string `json:"service" jsonschema:"the service's name or ID"`
	Path    string `json:"path" jsonschema:"the config file's path, from get_service_settings"`
	Deploy  bool   `json:"deploy,omitempty" jsonschema:"deploy the service right after saving"`
}) (string, error) {
	p, s, err := t.find(ctx, in.Project, in.Service)
	if err != nil {
		return "", err
	}
	if err := t.editService(ctx, p, s, func(svc map[string]any) error {
		files, _ := svc["configs"].([]any)
		i := findConfig(files, in.Path)
		if i < 0 {
			return fmt.Errorf("%s has no config file %s", s.Name, in.Path)
		}
		svc["configs"] = slices.Delete(files, i, i+1)
		return nil
	}); err != nil {
		return "", err
	}
	return t.saved(ctx, p, s, in.Deploy, fmt.Sprintf("Removed the config file %s from %s/%s.", in.Path, p.Name, s.Name))
}

func (t *Tools) addVolume(ctx context.Context, in struct {
	Project     string `json:"project" jsonschema:"the project's name or ID"`
	Service     string `json:"service" jsonschema:"the service's name or ID"`
	Path        string `json:"path" jsonschema:"the absolute path in the container whose files must be kept"`
	FromService string `json:"from_service,omitempty" jsonschema:"mount a volume of this other service of the project (name or ID) instead of adding a new one"`
	FromVolume  string `json:"from_volume,omitempty" jsonschema:"with from_service: the volume's ID, from that service's get_service_settings; its only volume when empty"`
	ReadOnly    bool   `json:"read_only,omitempty" jsonschema:"the service can read the volume but not write to it; Unix sockets on it still work"`
	Deploy      bool   `json:"deploy,omitempty" jsonschema:"deploy the service right after saving"`
}) (string, error) {
	mount := path.Clean(in.Path)
	if !strings.HasPrefix(in.Path, "/") || mount == "/" {
		return "", fmt.Errorf("path must be an absolute path other than /")
	}
	p, s, err := t.find(ctx, in.Project, in.Service)
	if err != nil {
		return "", err
	}
	var owner *service
	if in.FromService != "" {
		if owner, err = p.service(in.FromService); err != nil {
			return "", err
		}
	} else if in.FromVolume != "" {
		return "", fmt.Errorf("from_volume goes with from_service")
	}
	id, base, volume := "", "data", map[string]any{"path": mount}
	if in.ReadOnly {
		volume["read_only"] = true
	}
	if err := t.editManifest(ctx, p, func(m *manifestDoc) error {
		svc := m.service(s)
		if svc == nil {
			return fmt.Errorf("service %s is not in the project's configuration", s.Name)
		}
		if owner != nil {
			from, err := sharedVolume(m.service(owner), owner.Name, in.FromVolume)
			if err != nil {
				return err
			}
			volume["from"], base = from, from["volume"].(string)
		}
		list, _ := svc["volumes"].([]any)
		ids := map[string]bool{}
		for _, raw := range list {
			v, _ := raw.(map[string]any)
			if v["path"] == mount {
				return fmt.Errorf("%s already has a volume at %s", s.Name, mount)
			}
			used, _ := v["id"].(string)
			ids[used] = true
		}
		id = unique(base, func(s string) bool { return ids[s] })
		volume["id"] = id
		svc["volumes"] = append(list, volume)
		return nil
	}); err != nil {
		return "", err
	}
	if owner != nil {
		return t.saved(ctx, p, s, in.Deploy, fmt.Sprintf("Mounted %s's volume at %s in %s/%s. It cannot be removed from %s while it is mounted here.", owner.Name, mount, p.Name, s.Name, owner.Name))
	}
	return t.saved(ctx, p, s, in.Deploy, fmt.Sprintf("Added the volume %s at %s to %s/%s. Files the running container already wrote there are not copied into it.", id, mount, p.Name, s.Name))
}

// sharedVolume is the reference to one of svc's own volumes: the one named, or its only one.
func sharedVolume(svc map[string]any, name, volume string) (map[string]any, error) {
	var own []string
	list, _ := svc["volumes"].([]any)
	for _, raw := range list {
		if v, _ := raw.(map[string]any); v["from"] == nil {
			id, _ := v["id"].(string)
			own = append(own, id)
		}
	}
	switch {
	case len(own) == 0:
		return nil, fmt.Errorf("%s has no volume of its own to share: add one to it first", name)
	case volume == "" && len(own) > 1:
		return nil, fmt.Errorf("%s has several volumes; choose one as from_volume: %s", name, strings.Join(own, ", "))
	case volume == "":
		volume = own[0]
	case !slices.Contains(own, volume):
		return nil, fmt.Errorf("%s has no volume %q of its own; it has: %s", name, volume, strings.Join(own, ", "))
	}
	return map[string]any{"service": svc["id"], "volume": volume}, nil
}

func (t *Tools) suspendService(ctx context.Context, in serviceIn) (string, error) {
	return t.serviceJob(ctx, in, "suspend", "Suspending %s/%s as job %s. It is unreachable until resume_service; its configuration, domains and data stay.")
}

func (t *Tools) resumeService(ctx context.Context, in serviceIn) (string, error) {
	return t.serviceJob(ctx, in, "resume", "Resuming %s/%s as job %s. Follow it with get_job.")
}

func (t *Tools) serviceJob(ctx context.Context, in serviceIn, kind, msg string) (string, error) {
	p, s, err := t.find(ctx, in.Project, in.Service)
	if err != nil {
		return "", err
	}
	var q queued
	if err := t.client.Post(ctx, "/projects/"+api.P(p.ID)+"/services/"+api.P(s.key())+"/"+kind, nil, &q); err != nil {
		return "", err
	}
	return fmt.Sprintf(msg, p.Name, s.Name, q.ID), nil
}

func (t *Tools) stopProject(ctx context.Context, in projectIn) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	var q queued
	if err := t.client.Post(ctx, "/projects/"+api.P(p.ID)+"/stop", nil, &q); err != nil {
		return "", err
	}
	return fmt.Sprintf("Stopping every service of %s as job %s. Its configuration, domains and data stay; deploy starts it again.", p.Name, q.ID), nil
}
