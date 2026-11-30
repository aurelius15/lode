package components

import "testing"

func TestHumanCount(t *testing.T) {
	cases := map[int64]string{
		-1:            "–",
		0:             "0",
		999:           "999",
		1000:          "1K",
		1234:          "1.2K",
		9_960:         "10K",
		900_000:       "900K",
		999_600:       "1M",
		1_200_000:     "1.2M",
		4_800_000:     "4.8M",
		48_200_000:    "48M",
		3_100_000_000: "3.1B",
	}
	for n, want := range cases {
		if got := HumanCount(n); got != want {
			t.Errorf("HumanCount(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestHumanBytes(t *testing.T) {
	cases := map[int64]string{
		-1:                            "–",
		0:                             "0 B",
		512:                           "512 B",
		1024:                          "1 kB",
		16 * 1024:                     "16 kB",
		1536:                          "1.5 kB",
		840 * 1024 * 1024:             "840 MB",
		1023 * 1024:                   "1023 kB",
		1024*1024 - 1:                 "1 MB",
		2_254_857_830:                 "2.1 GB",
		5 * 1024 * 1024 * 1024 * 1024: "5 TB",
	}
	for n, want := range cases {
		if got := HumanBytes(n); got != want {
			t.Errorf("HumanBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
