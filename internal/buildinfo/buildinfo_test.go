package buildinfo

import "testing"

func TestVersionOf_FallsBackToTheModuleVersionOfAnUnstampedBuild(t *testing.T) {
	tests := []struct{ stamped, module, want string }{
		{"v0.2.0", "v0.3.0", "v0.2.0"}, // a release build keeps its stamp
		{"dev", "v0.2.0", "v0.2.0"},    // go install module@v0.2.0
		{"dev", "(devel)", "dev"},      // go build in a checkout without VCS stamping
		{"dev", "", "dev"},             // no build information
	}
	for _, tt := range tests {
		if got := versionOf(tt.stamped, tt.module); got != tt.want {
			t.Errorf("versionOf(%q, %q) = %q, want %q", tt.stamped, tt.module, got, tt.want)
		}
	}
}

func TestDescribe_LeavesOutWhatTheBuildDoesNotKnow(t *testing.T) {
	tests := []struct{ version, commit, date, want string }{
		{"v0.2.1", "0a5a83b8d348", "2026-12-07T10:00:00Z", "v0.2.1 (commit 0a5a83b8d348, built 2026-12-07T10:00:00Z)"},
		{"v0.2.1", "none", "unknown", "v0.2.1"}, // go install module@v0.2.1
		{"dev", "none", "unknown", "dev"},
	}
	for _, tt := range tests {
		if got := describe(tt.version, tt.commit, tt.date); got != tt.want {
			t.Errorf("describe(%q, %q, %q) = %q, want %q", tt.version, tt.commit, tt.date, got, tt.want)
		}
	}
}
