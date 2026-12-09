package pages

import "testing"

func TestSpacedGroupsThousandsWithNoBreakSpaces(t *testing.T) {
	for n, want := range map[int]string{
		0:         "0",
		999:       "999",
		1_000:     "1 000",
		200_000:   "200 000",
		1_234_567: "1 234 567",
		-12_345:   "-12 345",
	} {
		if got := spaced(n); got != want {
			t.Errorf("spaced(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestHumanBytesKeepsOneDecimalAtMost(t *testing.T) {
	for n, want := range map[int]string{
		0:         "0 B",
		1_023:     "1023 B",
		1_024:     "1 KB",
		200_000:   "195.3 KB",
		262_144:   "256 KB",
		1_048_576: "1 MB",
		3_145_728: "3 MB",
	} {
		if got := humanBytes(n); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
