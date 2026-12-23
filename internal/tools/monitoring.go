package tools

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/Zenavo-App/zenavo-mcp/internal/api"
)

// Alert rules, notification channels and log drains belong to a team. Their API answers never contain a URL's secret
// part, a token or a password; a webhook's signing secret is in the answer to its creation, and is left out here.

// monitored names the API collection of each kind of item, by the prefix of its ID.
var monitored = map[string]struct{ path, what string }{
	"alr_": {"/alert-rules", "alert rule"},
	"nch_": {"/notification-channels", "notification channel"},
	"ldr_": {"/log-drains", "log drain"},
}

const signingNote = " Zenavo signs what it sends; the user gets a signing secret with \"new secret\" in the console."

func (t *Tools) listMonitoring(ctx context.Context, in struct {
	Team string `json:"team,omitempty" jsonschema:"the team (name or ID); may be empty when there is only one"`
}) (string, error) {
	tm, err := t.team(ctx, in.Team)
	if err != nil {
		return "", err
	}
	base := "/teams/" + api.P(tm.ID)
	var rules struct {
		Rules []map[string]any `json:"rules"`
	}
	var channels struct {
		Channels []map[string]any `json:"channels"`
		Events   []string         `json:"events"`
	}
	var drains struct {
		Drains []map[string]any `json:"drains"`
	}
	for path, out := range map[string]any{"/alert-rules": &rules, "/notification-channels": &channels, "/log-drains": &drains} {
		if err := t.client.Get(ctx, base+path, out); err != nil {
			return "", err
		}
	}
	raw, err := asJSON(map[string]any{"team": tm.Name, "alert_rules": rules.Rules, "notification_channels": channels.Channels,
		"channel_events": channels.Events, "log_drains": drains.Drains})
	if err != nil {
		return "", err
	}
	// last_error can quote what the other end answered.
	return fence("Alert rules, notification channels and log drains:", raw), nil
}

// saveItem creates an item of a team's collection, or changes the one with this ID, and returns it.
func (t *Tools) saveItem(ctx context.Context, tm *team, prefix, id string, body map[string]any) (string, error) {
	kind := monitored[prefix]
	path, method := "/teams/"+api.P(tm.ID)+kind.path, http.MethodPost
	if id != "" {
		if !strings.HasPrefix(id, prefix) {
			return "", fmt.Errorf("%q is not an ID of the kind %s; list_monitoring shows them", id, kind.what)
		}
		path, method = path+"/"+api.P(id), http.MethodPatch
	}
	var out queued
	if err := t.client.Do(ctx, method, path, body, &out); err != nil {
		return "", err
	}
	verb := "Changed"
	if id == "" {
		verb = "Added"
	}
	return fmt.Sprintf("%s the %s %s of team %s.", verb, kind.what, out.ID, tm.Name), nil
}

// given collects the values that were passed, so an update leaves the others as they are.
func given(kv ...any) map[string]any {
	body := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		switch v := kv[i+1].(type) {
		case string:
			if v != "" {
				body[kv[i].(string)] = v
			}
		case *bool:
			if v != nil {
				body[kv[i].(string)] = *v
			}
		case *float64:
			if v != nil {
				body[kv[i].(string)] = *v
			}
		case int:
			if v != 0 {
				body[kv[i].(string)] = v
			}
		case []string:
			if len(v) > 0 {
				body[kv[i].(string)] = v
			}
		}
	}
	return body
}

func (t *Tools) setAlertRule(ctx context.Context, in struct {
	Team      string   `json:"team,omitempty" jsonschema:"the team (name or ID); may be empty when there is only one"`
	ID        string   `json:"id,omitempty" jsonschema:"change this rule (from list_monitoring), passing only what changes; a new rule when empty"`
	Name      string   `json:"name,omitempty" jsonschema:"a name for the rule; required for a new one"`
	Kind      string   `json:"kind,omitempty" jsonschema:"for a new rule: server_cpu, server_memory, server_disk (percent), service_cpu (millicores), service_memory (MiB) or log_match (lines per window)"`
	Server    string   `json:"server,omitempty" jsonschema:"for server_ kinds: the server (name or ID)"`
	Project   string   `json:"project,omitempty" jsonschema:"for service_ kinds and log_match: the project (name or ID)"`
	Service   string   `json:"service,omitempty" jsonschema:"for service_ kinds and log_match: the service, with project; log_match watches the whole project when empty"`
	Pattern   string   `json:"pattern,omitempty" jsonschema:"for log_match: the text to look for"`
	Threshold *float64 `json:"threshold,omitempty" jsonschema:"the value to alert at, in the kind's unit; required for a new rule"`
	Window    int      `json:"window_minutes,omitempty" jsonschema:"how long the value must stay there, or the window log lines are counted in: 1 to 60 minutes (5 for a new rule when empty)"`
	Enabled   *bool    `json:"enabled,omitempty" jsonschema:"for an existing rule: turn it on or off"`
}) (string, error) {
	switch {
	case in.ID == "" && (in.Name == "" || in.Kind == "" || in.Threshold == nil):
		return "", fmt.Errorf("a new rule needs name, kind and threshold")
	case in.ID == "" && in.Enabled != nil && !*in.Enabled:
		return "", fmt.Errorf("a new rule starts on; turn it off afterwards")
	case in.ID != "" && in.Kind != "":
		return "", fmt.Errorf("a rule keeps its kind; add another rule instead")
	case in.Service != "" && in.Project == "":
		return "", fmt.Errorf("name the service's project too")
	}
	if in.ID == "" && in.Window == 0 {
		in.Window = 5
	}
	tm, err := t.team(ctx, in.Team)
	if err != nil {
		return "", err
	}
	body := given("name", in.Name, "kind", in.Kind, "pattern", in.Pattern, "threshold", in.Threshold, "window_minutes", in.Window)
	if in.ID != "" && in.Enabled != nil {
		body["enabled"] = *in.Enabled
	}
	if in.Server != "" {
		srv, err := t.pickServer(ctx, tm, in.Server)
		if err != nil {
			return "", err
		}
		body["server_id"] = srv.ID
	}
	if in.Project != "" {
		p, err := t.project(ctx, in.Project)
		if err != nil {
			return "", err
		}
		body["project_id"], body["service"] = p.ID, ""
		if in.Service != "" {
			s, err := p.service(in.Service)
			if err != nil {
				return "", err
			}
			body["service"] = s.key()
		}
	}
	if len(body) == 0 {
		return "", fmt.Errorf("give at least one setting to change")
	}
	msg, err := t.saveItem(ctx, tm, "alr_", strings.TrimSpace(in.ID), body)
	if err != nil {
		return "", err
	}
	return msg + " Alerts go by email to the members who want them, and to notification channels with the alert_rule event.", nil
}

func (t *Tools) setNotificationChannel(ctx context.Context, in struct {
	Team     string   `json:"team,omitempty" jsonschema:"the team (name or ID); may be empty when there is only one"`
	ID       string   `json:"id,omitempty" jsonschema:"change this channel (from list_monitoring), passing only what changes; a new channel when empty"`
	Name     string   `json:"name,omitempty" jsonschema:"a name for the channel; required for a new one"`
	Kind     string   `json:"kind,omitempty" jsonschema:"for a new channel: slack, discord, telegram or webhook"`
	URL      string   `json:"url,omitempty" jsonschema:"for slack, discord and webhook: the https webhook address the user gives you"`
	BotToken string   `json:"bot_token,omitempty" jsonschema:"for telegram: the bot's token the user gives you"`
	ChatID   string   `json:"chat_id,omitempty" jsonschema:"for telegram: the chat ID, or a channel's @username"`
	Events   []string `json:"events,omitempty" jsonschema:"what to send; list_monitoring lists the names (channel_events), such as deploy_failed. Replaces the list; required for a new channel"`
	Enabled  *bool    `json:"enabled,omitempty" jsonschema:"for an existing channel: turn it on or off"`
}) (string, error) {
	if in.ID == "" && (in.Name == "" || in.Kind == "" || len(in.Events) == 0) {
		return "", fmt.Errorf("a new channel needs name, kind and events")
	}
	if in.ID != "" && in.Kind != "" {
		return "", fmt.Errorf("a channel keeps its kind; add another channel instead")
	}
	tm, err := t.team(ctx, in.Team)
	if err != nil {
		return "", err
	}
	body := given("name", in.Name, "kind", in.Kind, "url", in.URL, "bot_token", in.BotToken, "chat_id", in.ChatID, "events", in.Events, "enabled", in.Enabled)
	if len(body) == 0 {
		return "", fmt.Errorf("give at least one setting to change")
	}
	msg, err := t.saveItem(ctx, tm, "nch_", strings.TrimSpace(in.ID), body)
	if err != nil {
		return "", err
	}
	if in.Kind == "webhook" {
		msg += signingNote
	}
	return msg + " test_delivery sends a test message.", nil
}

func (t *Tools) setLogDrain(ctx context.Context, in struct {
	Team     string   `json:"team,omitempty" jsonschema:"the team (name or ID); may be empty when there is only one"`
	ID       string   `json:"id,omitempty" jsonschema:"change this log drain (from list_monitoring), passing only what changes; a new one when empty"`
	Name     string   `json:"name,omitempty" jsonschema:"a name for the log drain; required for a new one"`
	Kind     string   `json:"kind,omitempty" jsonschema:"for a new log drain: http, datadog, loki or elasticsearch"`
	URL      string   `json:"url,omitempty" jsonschema:"for http, loki and elasticsearch: the https address logs are sent to"`
	APIKey   string   `json:"api_key,omitempty" jsonschema:"for datadog, or elasticsearch without a user: the API key the user gives you"`
	Site     string   `json:"site,omitempty" jsonschema:"for datadog: the site, such as datadoghq.com or datadoghq.eu"`
	Username string   `json:"username,omitempty" jsonschema:"for loki and elasticsearch: the user, with password"`
	Password string   `json:"password,omitempty" jsonschema:"the password or token the user gives you"`
	TenantID string   `json:"tenant_id,omitempty" jsonschema:"for loki with several tenants"`
	Index    string   `json:"index,omitempty" jsonschema:"for elasticsearch: the index or data stream; a default when empty"`
	Projects []string `json:"projects,omitempty" jsonschema:"send only these projects' logs (names or IDs); replaces the list"`
	All      bool     `json:"all_projects,omitempty" jsonschema:"send the logs of every project of the team; a new log drain needs this or projects"`
	Enabled  *bool    `json:"enabled,omitempty" jsonschema:"for an existing log drain: turn it on or off"`
}) (string, error) {
	switch {
	case in.ID == "" && (in.Name == "" || in.Kind == ""):
		return "", fmt.Errorf("a new log drain needs name and kind")
	case in.ID != "" && in.Kind != "":
		return "", fmt.Errorf("a log drain keeps its kind; add another one instead")
	case in.All && len(in.Projects) > 0:
		return "", fmt.Errorf("choose projects or all_projects, not both")
	case in.ID == "" && !in.All && len(in.Projects) == 0:
		return "", fmt.Errorf("say whose logs to send: projects, or all_projects=true if the user wants every project's")
	}
	tm, err := t.team(ctx, in.Team)
	if err != nil {
		return "", err
	}
	body := given("name", in.Name, "kind", in.Kind, "url", in.URL, "api_key", in.APIKey, "site", in.Site, "username", in.Username,
		"password", in.Password, "tenant_id", in.TenantID, "index", in.Index, "enabled", in.Enabled)
	if in.All || len(in.Projects) > 0 {
		ids := []string{}
		for _, ref := range in.Projects {
			p, err := t.project(ctx, ref)
			if err != nil {
				return "", err
			}
			ids = append(ids, p.ID)
		}
		body["projects"], body["servers"] = ids, []string{}
	}
	if len(body) == 0 {
		return "", fmt.Errorf("give at least one setting to change")
	}
	msg, err := t.saveItem(ctx, tm, "ldr_", strings.TrimSpace(in.ID), body)
	if err != nil {
		return "", err
	}
	if in.Kind == "http" {
		msg += signingNote
	}
	return msg + " test_delivery sends a test line.", nil
}

type monitoredIn struct {
	Team string `json:"team,omitempty" jsonschema:"the team (name or ID); may be empty when there is only one"`
	ID   string `json:"id" jsonschema:"the ID from list_monitoring"`
}

// item resolves an ID from list_monitoring to its API path and what it is.
func (t *Tools) item(ctx context.Context, in monitoredIn) (path, what string, err error) {
	id := strings.TrimSpace(in.ID)
	kind, ok := monitored[id[:min(len(id), 4)]]
	if !ok {
		return "", "", fmt.Errorf("%q is not an ID from list_monitoring", in.ID)
	}
	tm, err := t.team(ctx, in.Team)
	if err != nil {
		return "", "", err
	}
	return "/teams/" + api.P(tm.ID) + kind.path + "/" + api.P(id), kind.what, nil
}

func (t *Tools) removeMonitoring(ctx context.Context, in monitoredIn) (string, error) {
	path, what, err := t.item(ctx, in)
	if err != nil {
		return "", err
	}
	if err := t.client.Do(ctx, http.MethodDelete, path, nil, nil); err != nil {
		return "", err
	}
	return fmt.Sprintf("Removed the %s %s.", what, in.ID), nil
}

func (t *Tools) testDelivery(ctx context.Context, in monitoredIn) (string, error) {
	path, what, err := t.item(ctx, in)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(strings.TrimSpace(in.ID), "alr_") {
		return "", fmt.Errorf("alert rules cannot be tested; test a notification channel instead")
	}
	if err := t.client.Post(ctx, path+"/test", nil, nil); err != nil {
		return "", err
	}
	return fmt.Sprintf("The %s accepted a test message.", what), nil
}
