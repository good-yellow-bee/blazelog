package privacy

import "testing"

func BenchmarkRoleErrorLines(b *testing.B) {
	m := Default()
	for format, line := range map[string]string{
		"nginx-error":  `2026/12/22 10:00:00 [error] 123#0: *42 open() "/srv/public/item" failed (2: No such file or directory), client: 203.0.113.7, server: shop.example.com, request: "GET /item HTTP/1.1", host: "shop.example.com"`,
		"apache-error": `[Tue Dec 22 10:00:00.123456 2026] [core:error] [pid 123:tid 123] [client 203.0.113.7:40400] AH00128: File does not exist: /srv/public/item`,
	} {
		b.Run(format, func(b *testing.B) {
			for b.Loop() {
				m.MaskText(line)
			}
		})
	}
}

func TestRoleAddressSkipsNameSearch(t *testing.T) {
	for _, line := range []string{"client: 203.0.113.7", "[client 203.0.113.7:40400]", "client " + IP} {
		if maybeRoleWord(line) {
			t.Errorf("unexpected name search for %q", line)
		}
	}
}

func checkRoleMask(t *testing.T, text string) {
	got := text
	if maybeRoleWord(text) {
		got = maskRoleNames(text)
	}
	if want := maskRoleNames(text); got != want {
		t.Fatalf("input %q: got %q, want %q", text, got, want)
	}
}

func TestRoleMaskGenerated(t *testing.T) {
	for _, text := range realistic {
		checkRoleMask(t, text)
	}
	for n := 0; n < generatedCount; n++ {
		checkRoleMask(t, generated(n))
	}
}

func FuzzRoleMask(f *testing.F) {
	for _, role := range []string{"customer", "client", "klient", "klienta", "klientka", "klientki", "recipient", "odbiorca", "buyer", "kupujący"} {
		for _, prefix := range []string{"", "x", "[client 203.0.113.7:40400] ", "client: 203.0.113.7, buyer Jan Nowak, "} {
			f.Add(prefix + role + "\f\t\r\n Łukasz Żak")
		}
		f.Add(role + " 203.0.113.7 Jan Nowak")
		f.Add("Jan Nowak " + role)
	}
	f.Add("Client Jan Nowak CLIENT Jan Nowak cLiEnT Jan Nowak")
	f.Add("client 203.0.113.7 client Jan Nowak")
	f.Fuzz(checkRoleMask)
}
