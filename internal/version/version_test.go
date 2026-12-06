package version

import "testing"

func TestString(t *testing.T) {
	want := "logs-aggregator dev"
	if got := String(); got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}

func TestStringOverride(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })

	tests := []struct {
		name    string
		version string
		want    string
	}{
		{"release", "1.2.3", "logs-aggregator 1.2.3"},
		{"empty", "", "logs-aggregator "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			Version = tt.version
			if got := String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}
