package tools

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Zenavo-App/zenavo-mcp/internal/api"
)

func cleanDomain(s string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
}

// domainOwner finds the service that has a domain.
func (p *project) domainOwner(domain string) *service {
	for i := range p.Services {
		for _, pt := range p.Services[i].Ports {
			if slices.ContainsFunc(pt.allDomains(), func(d string) bool { return strings.EqualFold(d, domain) }) {
				return &p.Services[i]
			}
		}
	}
	return nil
}

func (t *Tools) removeDomain(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Domain  string `json:"domain" jsonschema:"the full domain, as get_project shows it, without https://"`
	Apply   bool   `json:"apply,omitempty" jsonschema:"put it into effect now; a service whose ports also changed is deployed"`
}) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	domain := cleanDomain(in.Domain)
	s := p.domainOwner(domain)
	if s == nil {
		return "", fmt.Errorf("%s has no domain %q; get_project shows its domains", p.Name, in.Domain)
	}
	msg := fmt.Sprintf("Removed %s from %s/%s.", domain, p.Name, s.Name)
	// Generated domains are released, so their DNS record goes too; the user's own are only in the configuration.
	err = t.client.Do(ctx, http.MethodDelete, "/projects/"+api.P(p.ID)+"/domains/"+api.P(domain), nil, nil)
	switch {
	case err == nil:
		msg += " It was a generated domain: anyone can take the name now."
	case api.IsStatus(err, 404):
		if err := t.editService(ctx, p, s, func(svc map[string]any) error { return removeRawDomain(svc, domain) }); err != nil {
			return "", err
		}
		msg += " The user can delete its DNS record."
	default:
		return "", err
	}
	if !in.Apply {
		return msg + " The server stops serving it on the next deploy.", nil
	}
	var out struct {
		queued
		Mode string `json:"mode"`
	}
	if err := t.client.Post(ctx, "/projects/"+api.P(p.ID)+"/services/"+api.P(s.key())+"/domains/apply", nil, &out); err != nil {
		return "", fmt.Errorf("%s But the server still serves it, because that could not be put into effect: %w", msg, t.explain(err))
	}
	if out.ID == "" {
		return msg + " It is in effect.", nil
	}
	return fmt.Sprintf("%s Putting it into effect as job %s; follow it with get_job.", msg, out.ID), nil
}

// removeRawDomain takes domain off the port that has it; the next one, if any, becomes the port's first.
func removeRawDomain(svc map[string]any, domain string) error {
	ports, _ := svc["ports"].([]any)
	for _, raw := range ports {
		m, _ := raw.(map[string]any)
		first, _ := m["domain"].(string)
		if first == "" {
			continue
		}
		more, _ := m["domains"].([]any)
		all := append([]any{first}, more...)
		i := slices.IndexFunc(all, func(d any) bool { s, _ := d.(string); return strings.EqualFold(s, domain) })
		if i < 0 {
			continue
		}
		all = slices.Delete(all, i, i+1)
		delete(m, "domains")
		m["domain"] = nil
		if len(all) > 0 {
			m["domain"] = all[0]
		}
		if len(all) > 1 {
			m["domains"] = all[1:]
		}
		return nil
	}
	return fmt.Errorf("%s is not in the project's configuration", domain)
}

func (t *Tools) getDomainAccess(ctx context.Context, in projectIn) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	var out struct {
		Gateway bool `json:"gateway"`
		Rules   []struct {
			Domain  string   `json:"domain"`
			Mode    string   `json:"mode"`
			Sources []string `json:"sources"`
			State   string   `json:"state"`
			Message string   `json:"message"`
		} `json:"rules"`
	}
	if err := t.client.Get(ctx, "/projects/"+api.P(p.ID)+"/domains/access", &out); err != nil {
		return "", err
	}
	res := map[string]any{"project": p.Name, "gateway": out.Gateway, "rules": out.Rules}
	if !out.Gateway {
		res["note"] = "Rules only work while the project gateway is on (set_gateway)."
	}
	return asJSON(res)
}

func (t *Tools) setGateway(ctx context.Context, in struct {
	Project string `json:"project" jsonschema:"the project's name or ID"`
	Enabled bool   `json:"enabled" jsonschema:"true turns the gateway on; false turns it off, and then IP rules no longer protect any domain"`
}) (string, error) {
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	method, word := http.MethodPost, "on"
	if !in.Enabled {
		method, word = http.MethodDelete, "off"
	}
	var q queued
	if err := t.client.Do(ctx, method, "/projects/"+api.P(p.ID)+"/gateway", nil, &q); err != nil {
		return "", err
	}
	if q.ID == "" {
		return fmt.Sprintf("The gateway of %s is %s from its next deploy.", p.Name, word), nil
	}
	return fmt.Sprintf("Turning the gateway of %s %s as job %s; wait for it with get_job before setting rules.", p.Name, word, q.ID), nil
}

func (t *Tools) setDomainAccess(ctx context.Context, in struct {
	Project string   `json:"project" jsonschema:"the project's name or ID"`
	Domain  string   `json:"domain" jsonschema:"one of the project's domains"`
	Mode    string   `json:"mode" jsonschema:"allow (only the listed addresses get in), deny (the listed ones are kept out) or off (remove the rule: everyone gets in)"`
	Sources []string `json:"sources,omitempty" jsonschema:"IP addresses or CIDR ranges, for allow and deny; replaces the list"`
}) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	switch {
	case mode != "allow" && mode != "deny" && mode != "off":
		return "", fmt.Errorf("mode is allow, deny or off")
	case mode == "off" && len(in.Sources) > 0:
		return "", fmt.Errorf("off takes no sources")
	case mode != "off" && len(in.Sources) == 0:
		return "", fmt.Errorf("list the addresses in sources")
	}
	p, err := t.project(ctx, in.Project)
	if err != nil {
		return "", err
	}
	domain := cleanDomain(in.Domain)
	path := "/projects/" + api.P(p.ID) + "/domains/" + api.P(domain) + "/access"
	msg := fmt.Sprintf("Rule for %s: %s %s.", domain, mode, strings.Join(in.Sources, ", "))
	var q queued
	if mode == "off" {
		msg = fmt.Sprintf("Removed the IP rule of %s: everyone can open it.", domain)
		err = t.client.Do(ctx, http.MethodDelete, path, nil, &q)
	} else {
		err = t.client.Do(ctx, http.MethodPut, path, map[string]any{"mode": mode, "sources": in.Sources}, &q)
	}
	if api.IsStatus(err, 409) && strings.Contains(err.Error(), "gateway first") {
		return "", fmt.Errorf("%w. set_gateway turns it on, if the user agrees", err)
	}
	if err != nil {
		return "", err
	}
	if q.ID == "" {
		return msg + " It is saved and applies once the domain is deployed.", nil
	}
	return fmt.Sprintf("%s Putting it into effect as job %s; follow it with get_job.", msg, q.ID), nil
}
