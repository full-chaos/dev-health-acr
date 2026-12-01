package config

import "testing"

// CHAOS-13070: both investment from-ops switches are on unless a deployment
// sets one false; a value that is not a boolean is refused; the startup
// attributes report each.
func TestInvestmentFromOpsSwitchesDefaultOn(t *testing.T) {
	for _, sw := range []struct {
		name   string
		envVar string
		env    string
		field  func(Config) bool
		attr   string
		make   func(bool) Config
	}{
		{
			name: "repository", envVar: ContextFabricInvestmentRepositoryFromOpsEnabledEnvVar, env: "ACR_CONTEXT_FABRIC_INVESTMENT_REPOSITORY_FROM_OPS_ENABLED",
			field: func(c Config) bool { return c.ContextFabricInvestmentRepositoryFromOpsEnabled },
			attr:  "context_fabric_investment_repository_from_ops_enabled",
			make:  func(on bool) Config { return Config{ContextFabricInvestmentRepositoryFromOpsEnabled: on} },
		},
		{
			name: "team", envVar: ContextFabricInvestmentTeamFromOpsEnabledEnvVar, env: "ACR_CONTEXT_FABRIC_INVESTMENT_TEAM_FROM_OPS_ENABLED",
			field: func(c Config) bool { return c.ContextFabricInvestmentTeamFromOpsEnabled },
			attr:  "context_fabric_investment_team_from_ops_enabled",
			make:  func(on bool) Config { return Config{ContextFabricInvestmentTeamFromOpsEnabled: on} },
		},
	} {
		t.Run(sw.name, func(t *testing.T) {
			if sw.envVar != sw.env {
				t.Fatalf("env var %q, want %q", sw.envVar, sw.env)
			}
			for _, tc := range []struct {
				value   string
				set     bool
				want    bool
				wantErr bool
			}{
				{set: false, want: true},
				{value: "", set: true, want: true},
				{value: "true", set: true, want: true},
				{value: "false", set: true, want: false},
				{value: "sometimes", set: true, wantErr: true},
			} {
				lookup := func(key string) (string, bool) {
					if key == sw.env && tc.set {
						return tc.value, true
					}
					return "", false
				}
				var cfg Config
				err := loadHostedRuntimeValues(lookup, &cfg, false, false, false)
				if tc.wantErr {
					if err == nil {
						t.Errorf("value %q: no error", tc.value)
					}
					continue
				}
				if err != nil {
					t.Fatalf("value %q: %v", tc.value, err)
				}
				if got := sw.field(cfg); got != tc.want {
					t.Errorf("value %q (set=%v): enabled = %v, want %v", tc.value, tc.set, got, tc.want)
				}
			}
			for _, enabled := range []bool{true, false} {
				attrs := sw.make(enabled).SafeAttributes()
				found := false
				for i := 0; i+1 < len(attrs); i += 2 {
					if attrs[i] == sw.attr && attrs[i+1] == enabled {
						found = true
					}
				}
				if !found {
					t.Errorf("SafeAttributes does not report enabled=%v", enabled)
				}
			}
		})
	}
}
