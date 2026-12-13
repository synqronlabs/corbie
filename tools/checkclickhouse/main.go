// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Command checkclickhouse validates the rendered ClickHouse base: one cluster and one keeper
// cluster, every service user's password from the clickhouse-auth Secret, and each user's exact
// grants. It reads the rendered YAML on standard input, after kustomize and before kubeconform.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"sort"

	"gopkg.in/yaml.v3"
)

// cluster is the part of the ClickHouseCluster and KeeperCluster the check reads.
type cluster struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		KeeperClusterRef struct {
			Name string `yaml:"name"`
		} `yaml:"keeperClusterRef"`
		ContainerTemplate struct {
			Env []struct {
				Name      string `yaml:"name"`
				ValueFrom struct {
					SecretKeyRef struct {
						Name string `yaml:"name"`
						Key  string `yaml:"key"`
					} `yaml:"secretKeyRef"`
				} `yaml:"valueFrom"`
			} `yaml:"env"`
		} `yaml:"containerTemplate"`
		Settings struct {
			DefaultUserPassword struct {
				PasswordType string `yaml:"passwordType"`
				Secret       struct {
					Name string `yaml:"name"`
					Key  string `yaml:"key"`
				} `yaml:"secret"`
			} `yaml:"defaultUserPassword"`
			ExtraUsersConfig struct {
				Users map[string]user `yaml:"users"`
			} `yaml:"extraUsersConfig"`
		} `yaml:"settings"`
	} `yaml:"spec"`
}

type user struct {
	Password []map[string]string `yaml:"password"`
	Grants   struct {
		Query []string `yaml:"query"`
	} `yaml:"grants"`
}

// expectedUser is one service account's credential source and exact grant list.
type expectedUser struct {
	env       string
	secretKey string
	grants    []string
}

const authSecret = "clickhouse-auth" //nolint:gosec // G101: a Secret name, not a credential.

var expectedUsers = map[string]expectedUser{
	"corbie": {
		env: "CORBIE_CLICKHOUSE_PASSWORD", secretKey: "corbie-password",
		grants: []string{"GRANT ALL ON default.*"},
	},
	"ledger_writer": {
		env: "LEDGER_WRITER_CLICKHOUSE_PASSWORD", secretKey: "ledger-writer-password",
		grants: []string{
			"GRANT SHOW TABLES ON default.*",
			"GRANT SHOW COLUMNS ON default.*",
			"GRANT SELECT ON default.goose_db_version",
			"GRANT INSERT ON default.mail_events",
			"GRANT SELECT (tenant_id, accepted_eml_sha256, rendered_eml_sha256, body_sha256, listener_id, direction, stream_type, occurred_at, event_id, schema_version, message_ref, task_id) ON default.mail_events",
		},
	},
	"control_plane_analytics": {
		env: "CONTROL_PLANE_ANALYTICS_CLICKHOUSE_PASSWORD", secretKey: "control-plane-analytics-password",
		grants: []string{
			"GRANT SHOW TABLES ON default.*",
			"GRANT SHOW COLUMNS ON default.*",
			"GRANT SELECT ON default.goose_db_version",
			"GRANT SELECT ON default.mail_events",
		},
	},
	"smtp_feedback": { //nolint:gosec // G101: a Secret key name, not a credential.
		env: "SMTP_FEEDBACK_CLICKHOUSE_PASSWORD", secretKey: "smtp-feedback-password",
		grants: []string{
			"GRANT SHOW TABLES ON default.*",
			"GRANT SHOW COLUMNS ON default.*",
			"GRANT SELECT ON default.goose_db_version",
			"GRANT SELECT ON default.mail_event_hashes",
		},
	},
}

func main() {
	if err := run(os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, "check-clickhouse:", err)
		os.Exit(1)
	}
}

func run(r io.Reader) error {
	decoder := yaml.NewDecoder(r)
	var clicks, keepers []cluster
	for {
		var doc cluster
		if err := decoder.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fmt.Errorf("decode rendered YAML: %w", err)
		}
		switch doc.Kind {
		case "ClickHouseCluster":
			clicks = append(clicks, doc)
		case "KeeperCluster":
			keepers = append(keepers, doc)
		}
	}
	if len(clicks) != 1 || len(keepers) != 1 {
		return fmt.Errorf("want one ClickHouseCluster and one KeeperCluster, found %d and %d", len(clicks), len(keepers))
	}
	if clicks[0].Metadata.Name == "" || clicks[0].Metadata.Name != keepers[0].Metadata.Name {
		return fmt.Errorf("cluster %q does not reference keeper cluster %q", clicks[0].Metadata.Name, keepers[0].Metadata.Name)
	}
	if clicks[0].Spec.KeeperClusterRef.Name != keepers[0].Metadata.Name {
		return fmt.Errorf("ClickHouseCluster.keeperClusterRef is %q, want %q", clicks[0].Spec.KeeperClusterRef.Name, keepers[0].Metadata.Name)
	}
	return checkUsers(clicks[0])
}

func checkUsers(c cluster) error {
	defaultSecret := c.Spec.Settings.DefaultUserPassword.Secret
	if defaultSecret.Name != authSecret || defaultSecret.Key != "default-password" {
		return fmt.Errorf("default user password comes from %s/%s, want %s/default-password", defaultSecret.Name, defaultSecret.Key, authSecret)
	}
	env := make(map[string]struct{ secret, key string }, len(c.Spec.ContainerTemplate.Env))
	for _, entry := range c.Spec.ContainerTemplate.Env {
		env[entry.Name] = struct {
			secret, key string
		}{entry.ValueFrom.SecretKeyRef.Name, entry.ValueFrom.SecretKeyRef.Key}
	}
	actual := c.Spec.Settings.ExtraUsersConfig.Users
	names := make([]string, 0, len(actual))
	for name := range actual {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) != len(expectedUsers) {
		return fmt.Errorf("found users %v, want exactly %v", names, expectedNames())
	}
	for _, name := range names {
		want, ok := expectedUsers[name]
		if !ok {
			return fmt.Errorf("unexpected ClickHouse user %q", name)
		}
		got := actual[name]
		if err := checkPassword(name, want, got); err != nil {
			return err
		}
		if err := checkGrants(name, want, got); err != nil {
			return err
		}
		if entry, ok := env[want.env]; !ok || entry.secret != authSecret || entry.key != want.secretKey {
			return fmt.Errorf("user %q needs env %s from %s/%s", name, want.env, authSecret, want.secretKey)
		}
	}
	return nil
}

func checkPassword(name string, want expectedUser, got user) error {
	if len(got.Password) != 1 || got.Password[0]["@from_env"] != want.env {
		return fmt.Errorf("user %q password is %v, want @from_env %s", name, got.Password, want.env)
	}
	return nil
}

func checkGrants(name string, want expectedUser, got user) error {
	if !reflect.DeepEqual(got.Grants.Query, want.grants) {
		return fmt.Errorf("user %q grants are %v, want %v", name, got.Grants.Query, want.grants)
	}
	return nil
}

func expectedNames() []string {
	names := make([]string, 0, len(expectedUsers))
	for name := range expectedUsers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
