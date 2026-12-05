package types

import "testing"

func TestParseMappingString(t *testing.T) {
	for _, tc := range []struct {
		spec          string
		first, second string
		fport, sport  int
	}{
		{"1234", "", "", 1234, 1234},
		{"1234:4321", "", "", 1234, 4321},
		{"1234:192.168.1.1:4321", "", "192.168.1.1", 1234, 4321},
		{"192.168.1.2:1234:192.168.1.1:4321", "192.168.1.2", "192.168.1.1", 1234, 4321},
		{":1234:192.168.1.1:4321", "", "192.168.1.1", 1234, 4321},
		{"1234:[2000::1]:4321", "", "2000::1", 1234, 4321},
		{"[2001::1]:1234:[2000::1]:4321", "2001::1", "2000::1", 1234, 4321},
	} {
		first, fport, second, sport, err := parseMappingString(tc.spec)
		if err != nil {
			t.Fatalf("%s: %v", tc.spec, err)
		}
		if first != tc.first || fport != tc.fport || second != tc.second || sport != tc.sport {
			t.Fatalf("%s: got %q %d %q %d, want %q %d %q %d", tc.spec,
				first, fport, second, sport, tc.first, tc.fport, tc.second, tc.sport)
		}
	}
	for _, spec := range []string{"a", "1234:a", "0", "1234:192.168.1.1:a"} {
		if _, _, _, _, err := parseMappingString(spec); err == nil {
			t.Fatalf("%s: want an error", spec)
		}
	}
}
