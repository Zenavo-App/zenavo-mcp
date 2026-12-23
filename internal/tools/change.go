package tools

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/Zenavo-App/zenavo-mcp/internal/api"
)

// manifestDoc is a project's configuration as GET /projects/{pid}/manifest returns it. The manifest is kept as
// generic JSON so fields this program does not know survive an edit unchanged.
type manifestDoc struct {
	Manifest map[string]any `json:"manifest"`
	Revision int            `json:"revision"`
	ServerID string         `json:"server_id"`
}

func (t *Tools) manifest(ctx context.Context, projectID string) (*manifestDoc, error) {
	var m manifestDoc
	if err := t.client.Get(ctx, "/projects/"+api.P(projectID)+"/manifest", &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// service finds a service's entry in the manifest by ID, or by name for services saved before IDs.
func (m *manifestDoc) service(s *service) map[string]any {
	list, _ := m.Manifest["services"].([]any)
	for _, item := range list {
		svc, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := svc["id"].(string); id != "" && id == s.ID {
			return svc
		}
		if name, _ := svc["name"].(string); s.ID == "" && name == s.Name {
			return svc
		}
	}
	return nil
}

// editManifest changes a project's configuration and saves it, retrying once if someone else saved in between.
func (t *Tools) editManifest(ctx context.Context, p *project, change func(m *manifestDoc) error) error {
	for attempt := 0; ; attempt++ {
		m, err := t.manifest(ctx, p.ID)
		if err != nil {
			return err
		}
		if err := change(m); err != nil {
			return err
		}
		err = t.client.Do(ctx, "PUT", "/projects/"+api.P(p.ID), map[string]any{"manifest": m.Manifest, "server_id": m.ServerID, "revision": m.Revision}, nil)
		if api.IsStatus(err, 409) && attempt == 0 && strings.Contains(err.Error(), "reload") {
			continue // the configuration changed since we read it
		}
		return err
	}
}

// editService changes one service's entry in the project's configuration and saves it.
func (t *Tools) editService(ctx context.Context, p *project, s *service, change func(svc map[string]any) error) error {
	return t.editManifest(ctx, p, func(m *manifestDoc) error {
		svc := m.service(s)
		if svc == nil {
			return fmt.Errorf("service %s is not in the project's configuration", s.Name)
		}
		return change(svc)
	})
}

// editEnv changes one service's environment and saves the project.
func (t *Tools) editEnv(ctx context.Context, p *project, s *service, change func(env map[string]any) error) error {
	return t.editService(ctx, p, s, func(svc map[string]any) error {
		env, _ := svc["env"].(map[string]any)
		if env == nil {
			env = map[string]any{}
		}
		if err := change(env); err != nil {
			return err
		}
		svc["env"] = env
		return nil
	})
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

type queued struct {
	ID string `json:"id"`
}

func (t *Tools) deploy(ctx context.Context, in struct {
	Project         string `json:"project" jsonschema:"the project's name or ID"`
	Service         string `json:"service,omitempty" jsonschema:"only this service (name or ID); the whole project when empty"`
	AcknowledgeInit bool   `json:"acknowledge_init,omitempty" jsonschema:"set only after the user agreed to run the service's initialization commands, which can change data"`
}) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	path, what := "/projects/"+api.P(p.ID)+"/deploy", p.Name
	if in.Service != "" {
		s, err := p.service(in.Service)
		if err != nil {
			return "", err
		}
		path, what = "/projects/"+api.P(p.ID)+"/services/"+api.P(s.key())+"/deploy", p.Name+"/"+s.Name
	}
	var q queued
	err = t.client.Post(ctx, path, map[string]bool{"acknowledge_init": in.AcknowledgeInit}, &q)
	if api.IsStatus(err, 409) && strings.Contains(err.Error(), "Initialization commands") {
		return "", fmt.Errorf("%w. This deploy runs initialization commands that can change data. Ask the user; only if they agree, call deploy again with acknowledge_init=true", err)
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Deploy of %s queued as job %s. Follow it with get_job (job=%q, wait_seconds=60).", what, q.ID, q.ID), nil
}

func (t *Tools) rollback(ctx context.Context, in struct {
	Project    string `json:"project" jsonschema:"the project's name or ID"`
	Service    string `json:"service,omitempty" jsonschema:"roll back only this service (name or ID); the whole project when empty"`
	Deployment string `json:"deployment" jsonschema:"the ID of an earlier successful deployment, from list_deployments"`
}) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	target := strings.TrimSpace(in.Deployment)
	if target == "" {
		return "", fmt.Errorf("name the deployment to return to (an ID from list_deployments)")
	}
	path, what := "/projects/"+api.P(p.ID)+"/rollback", p.Name
	if in.Service != "" {
		s, err := p.service(in.Service)
		if err != nil {
			return "", err
		}
		path, what = "/projects/"+api.P(p.ID)+"/services/"+api.P(s.key())+"/rollback", p.Name+"/"+s.Name
	}
	var q queued
	if err := t.client.Post(ctx, path, map[string]string{"target_job": target}, &q); err != nil {
		return "", err
	}
	return fmt.Sprintf("Rollback of %s to %s queued as job %s. Follow it with get_job.", what, target, q.ID), nil
}

func (t *Tools) restart(ctx context.Context, in serviceIn) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	s, err := p.service(in.Service)
	if err != nil {
		return "", err
	}
	var q queued
	if err := t.client.Post(ctx, "/projects/"+api.P(p.ID)+"/services/"+api.P(s.key())+"/restart", nil, &q); err != nil {
		return "", err
	}
	if q.ID == "" {
		return fmt.Sprintf("Restarting %s/%s.", p.Name, s.Name), nil
	}
	return fmt.Sprintf("Restart of %s/%s queued as job %s.", p.Name, s.Name, q.ID), nil
}

func (t *Tools) setEnv(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Service string `json:"service" jsonschema:"the service's name or ID"`
	Name    string `json:"name" jsonschema:"the variable's name, like DATABASE_URL"`
	Value   string `json:"value" jsonschema:"the value; it is stored encrypted and never shown back. ${OTHER} references another variable"`
	Deploy  bool   `json:"deploy,omitempty" jsonschema:"deploy the service right after saving, so the change takes effect now"`
}) (string, error) {
	if !envName.MatchString(in.Name) {
		return "", fmt.Errorf("%q is not a valid variable name (letters, digits and _, not starting with a digit)", in.Name)
	}
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	s, err := p.service(in.Service)
	if err != nil {
		return "", err
	}
	existed := false
	if err := t.editEnv(ctx, p, s, func(env map[string]any) error {
		_, existed = env[in.Name]
		env[in.Name] = in.Value
		return nil
	}); err != nil {
		return "", err
	}
	verb := map[bool]string{true: "Updated", false: "Added"}[existed]
	msg := fmt.Sprintf("%s %s on %s/%s (value hidden).", verb, in.Name, p.Name, s.Name)
	if !in.Deploy {
		return msg + " It takes effect on the next deploy of this service.", nil
	}
	var q queued
	if err := t.client.Post(ctx, "/projects/"+api.P(p.ID)+"/services/"+api.P(s.key())+"/deploy", map[string]bool{}, &q); err != nil {
		return "", fmt.Errorf("%s But the deploy did not start: %w", msg, t.explain(err))
	}
	return fmt.Sprintf("%s Deploy queued as job %s; follow it with get_job.", msg, q.ID), nil
}

func (t *Tools) unsetEnv(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Service string `json:"service" jsonschema:"the service's name or ID"`
	Name    string `json:"name" jsonschema:"the variable's name"`
}) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	s, err := p.service(in.Service)
	if err != nil {
		return "", err
	}
	if err := t.editEnv(ctx, p, s, func(env map[string]any) error {
		if _, ok := env[in.Name]; !ok {
			return fmt.Errorf("%s/%s has no variable %s", p.Name, s.Name, in.Name)
		}
		delete(env, in.Name)
		return nil
	}); err != nil {
		return "", err
	}
	return fmt.Sprintf("Removed %s from %s/%s. It takes effect on the next deploy of this service.", in.Name, p.Name, s.Name), nil
}

// githubRepo is owner/repo of a github.com repository, or "" for any other source.
func githubRepo(git string) string {
	u, err := url.Parse(git)
	if err != nil || !strings.EqualFold(u.Hostname(), "github.com") {
		return ""
	}
	return strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
}

func (t *Tools) setAutoDeploy(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Service string `json:"service" jsonschema:"the service's name or ID"`
	Enabled bool   `json:"enabled" jsonschema:"true: a push to the service's branch deploys it; false: only deploys someone starts"`
}) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	s, err := p.service(in.Service)
	if err != nil {
		return "", err
	}
	what := p.Name + "/" + s.Name
	doc, err := t.manifest(ctx, p.ID)
	if err != nil {
		return "", err
	}
	svc := doc.service(s)
	if svc == nil {
		return "", fmt.Errorf("service %s is not in the project's configuration", s.Name)
	}
	src, _ := svc["source"].(map[string]any)
	git, _ := src["git"].(string)
	upload, _ := src["upload"].(string)
	note := ""
	if in.Enabled {
		repo := githubRepo(git)
		if repo == "" || upload != "" {
			return "", fmt.Errorf("%s is not built from a GitHub repository, so no push can deploy it", what)
		}
		err := t.client.Get(ctx, "/github/branches"+query("project_id", p.ID, "repo", repo), nil)
		switch {
		case api.IsStatus(err, 404):
			return "", fmt.Errorf("Zenavo gets no pushes from %s: the user has to give the team's GitHub connection access to it in the console first. Nothing was changed", repo)
		case err != nil:
			note = " Whether Zenavo gets pushes from " + repo + " could not be checked: " + t.explain(err).Error()
		}
	}
	if err := t.editService(ctx, p, s, func(svc map[string]any) error {
		src, _ := svc["source"].(map[string]any)
		if now, _ := src["git"].(string); now != git {
			return fmt.Errorf("the source of %s changed meanwhile; look at it again", what)
		}
		if src != nil {
			src["auto_deploy"] = in.Enabled
		}
		return nil
	}); err != nil {
		return "", err
	}
	if !in.Enabled {
		return fmt.Sprintf("Pushes no longer deploy %s. Use deploy to deploy it.", what), nil
	}
	// Three failed push deploys in a row pause it; turning it on means the user wants pushes to deploy again.
	if err := t.client.Post(ctx, "/projects/"+api.P(p.ID)+"/services/"+api.P(s.key())+"/auto-deploy/resume", nil, nil); err != nil {
		note += " If it was paused after failed deploys, it still is: " + t.explain(err).Error()
	}
	if p.ActiveJob == nil {
		note += " The project has to be deployed once before pushes deploy it."
	}
	if init, _ := svc["init"].([]any); len(init) > 0 {
		note += " Its initialization commands, which can change data, run on every push without asking: tell the user."
	}
	ref, _ := src["ref"].(string)
	return fmt.Sprintf("Every push to %s of %s now deploys %s. It takes effect right away; nothing was deployed now.%s", ref, githubRepo(git), what, note), nil
}
