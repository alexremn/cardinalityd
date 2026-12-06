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
