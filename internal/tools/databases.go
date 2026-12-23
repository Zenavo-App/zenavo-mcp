package tools

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// generatedPassword is replaced by the control plane with a random password when the configuration is saved, so a
// secret never passes through the model. Every occurrence within one service shares one password.
const generatedPassword = "${PASSWORD}"

// dbKind is a one-click database, the same as in the console's Add Service → Databases.
type dbKind struct {
	kind     string
	aliases  []string
	versions []string // the first is the default
	build    func(host, version string) map[string]any
}

var envPrefix = regexp.MustCompile(`[^A-Z0-9]+`)

// dbShared are the variables a database exports to the other services, named after its hostname
// ("postgresql-2" → POSTGRESQL_2_…) so two databases of one kind never export the same name.
func dbShared(host, url string, port int) (map[string]any, []any) {
	p := envPrefix.ReplaceAllString(strings.ToUpper(host), "_")
	env := map[string]any{
		p + "_CONNECTION_STRING": url,
		p + "_HOST":              "${CONTAINER_HOSTNAME}.zenavo.internal",
		p + "_PORT":              strconv.Itoa(port),
		p + "_DB_PASSWORD":       generatedPassword,
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	expose := make([]any, len(keys))
	for i, k := range keys {
		expose[i] = k
	}
	return env, expose
}

func dbService(image string, port int, dataPath, url string, env map[string]any, health []string, start int, command []string) func(host string) map[string]any {
	return func(host string) map[string]any {
		shared, expose := dbShared(host, url, port)
		for k, v := range env {
			shared[k] = v
		}
		hc := make([]any, len(health))
		for i, c := range health {
			hc[i] = c
		}
		svc := map[string]any{
			"source":      map[string]any{"image": image},
			"env":         shared,
			"expose":      expose,
			"ports":       []any{map[string]any{"id": "database", "port": port, "type": "TCP"}},
			"volumes":     []any{map[string]any{"id": "data", "path": dataPath}},
			"healthcheck": map[string]any{"command": hc, "interval": 10, "timeout": 5, "retries": 6, "start_period": start},
		}
		if command != nil {
			cmd := make([]any, len(command))
			for i, c := range command {
				cmd[i] = c
			}
			svc["command"] = cmd
		}
		return svc
	}
}

var databases = []dbKind{
	{kind: "postgresql", aliases: []string{"postgres", "pg"}, versions: []string{"18", "17", "16", "15", "14"},
		build: func(host, v string) map[string]any {
			// From 18 the image keeps data in /var/lib/postgresql/<major>/docker and expects the volume one level up.
			modern, _ := strconv.Atoi(v)
			env := map[string]any{"POSTGRES_USER": "postgres", "POSTGRES_PASSWORD": generatedPassword, "POSTGRES_DB": "zenavo"}
			data := "/var/lib/postgresql"
			if modern < 18 {
				env["PGDATA"] = "/var/lib/postgresql/data/pgdata"
				data = "/var/lib/postgresql/data"
			}
			return dbService("postgres:"+v, 5432, data, "postgresql://postgres:${PASSWORD}@${CONTAINER_HOSTNAME}.zenavo.internal:5432/zenavo",
				env, []string{"pg_isready", "-U", "postgres"}, 10, nil)(host)
		}},
	{kind: "mysql", versions: []string{"8.4", "9", "8.0"},
		build: func(host, v string) map[string]any {
			return dbService("mysql:"+v, 3306, "/var/lib/mysql", "mysql://root:${PASSWORD}@${CONTAINER_HOSTNAME}.zenavo.internal:3306/zenavo",
				map[string]any{"MYSQL_ROOT_PASSWORD": generatedPassword, "MYSQL_DATABASE": "zenavo"},
				[]string{"sh", "-c", `mysqladmin ping -h 127.0.0.1 -p"$MYSQL_ROOT_PASSWORD"`}, 20, nil)(host)
		}},
	{kind: "mariadb", versions: []string{"11.8", "11.4", "10.11"},
		build: func(host, v string) map[string]any {
			return dbService("mariadb:"+v, 3306, "/var/lib/mysql", "mysql://root:${PASSWORD}@${CONTAINER_HOSTNAME}.zenavo.internal:3306/zenavo",
				map[string]any{"MARIADB_ROOT_PASSWORD": generatedPassword, "MARIADB_DATABASE": "zenavo"},
				[]string{"healthcheck.sh", "--connect", "--innodb_initialized"}, 20, nil)(host)
		}},
	{kind: "mongodb", aliases: []string{"mongo"}, versions: []string{"8.0", "7.0", "6.0"},
		build: func(host, v string) map[string]any {
			return dbService("mongo:"+v, 27017, "/data/db", "mongodb://mongo:${PASSWORD}@${CONTAINER_HOSTNAME}.zenavo.internal:27017",
				map[string]any{"MONGO_INITDB_ROOT_USERNAME": "mongo", "MONGO_INITDB_ROOT_PASSWORD": generatedPassword},
				[]string{"mongosh", "--quiet", "--eval", `db.adminCommand("ping")`}, 20, nil)(host)
		}},
	{kind: "redis", versions: []string{"8-alpine", "7.4-alpine", "7.2-alpine"},
		build: func(host, v string) map[string]any {
			return dbService("redis:"+v, 6379, "/data", "redis://:${PASSWORD}@${CONTAINER_HOSTNAME}.zenavo.internal:6379",
				map[string]any{"REDIS_PASSWORD": generatedPassword},
				[]string{"sh", "-c", `redis-cli -a "$REDIS_PASSWORD" --no-auth-warning ping`}, 5,
				[]string{"sh", "-c", `exec redis-server --requirepass "$REDIS_PASSWORD" --appendonly yes`})(host)
		}},
	{kind: "valkey", versions: []string{"8-alpine", "7.2-alpine"},
		build: func(host, v string) map[string]any {
			return dbService("valkey/valkey:"+v, 6379, "/data", "redis://:${PASSWORD}@${CONTAINER_HOSTNAME}.zenavo.internal:6379",
				map[string]any{"VALKEY_PASSWORD": generatedPassword},
				[]string{"sh", "-c", `valkey-cli -a "$VALKEY_PASSWORD" --no-auth-warning ping`}, 5,
				[]string{"sh", "-c", `exec valkey-server --requirepass "$VALKEY_PASSWORD" --appendonly yes`})(host)
		}},
}

// parseDatabase reads kind[:version]; a version may be given with or without its -alpine suffix.
func parseDatabase(s string) (*dbKind, string, error) {
	kind, version, _ := strings.Cut(strings.ToLower(strings.TrimSpace(s)), ":")
	var kinds []string
	for i := range databases {
		d := &databases[i]
		kinds = append(kinds, d.kind)
		if d.kind != kind && !slices.Contains(d.aliases, kind) {
			continue
		}
		if version == "" {
			return d, d.versions[0], nil
		}
		for _, v := range d.versions {
			if v == version || strings.TrimSuffix(v, "-alpine") == version {
				return d, v, nil
			}
		}
		return nil, "", fmt.Errorf("%s versions: %s", d.kind, strings.Join(d.versions, ", "))
	}
	return nil, "", fmt.Errorf("unknown database %q; choose %s", kind, strings.Join(kinds, ", "))
}
