//go:build darwin

package agent

import "testing"

func TestParseLSAppInfoName(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "front block",
			in:   "\"Ghostty\" ASN:0x0-0x1d01d: (in front)\n    bundleID=[ NULL ]\n",
			want: "Ghostty",
		},
		{
			name: "name key fallback",
			in:   "\"name\"=\"Google Chrome\"\n\"bundleID\"=\"com.google.Chrome\"\n",
			want: "Google Chrome",
		},
		{name: "empty", in: "no quoted name here\n", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseLSAppInfoName([]byte(tc.in))
			if tc.want == "" {
				if err == nil {
					t.Fatalf("parseLSAppInfoName(%q) = %q, want error", tc.in, got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("parseLSAppInfoName(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
			}
		})
	}
}
