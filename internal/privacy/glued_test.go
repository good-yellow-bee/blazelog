package privacy

import "testing"

func TestTextGluedToASecretMarkerInAPassword(t *testing.T) {
	t.Parallel()
	masks(t, map[string]string{
		"password=[secret]violet&x=1": "password=[secret]&x=[query]",
		"pwd: [secret]violet done":    "pwd: [secret] done",
		"password=[secret][token]x":   "password=[secret]",
		"password=[secret] done":      "password=[secret] done",
		"password=[secret].":          "password=[secret].",
		"(password=[secret])":         "(password=[secret])",
		"password='x'|status=500":     "password=[secret]|status=500",
		"(password='x')->connect()":   "(password=[secret])->connect()",
		"password=[secret]:status=ok": "password=[secret]",
		"password=[secret]: next":     "password=[secret]: next",
		"password=[secret]-violet":    "password=[secret]",
		"password=[secret]_violet.":   "password=[secret].",
		"pwd=[secret].violet":         "pwd=[secret]",
		"password=[secret]+violet":    "password=[secret]",
		"password=[secret]/violet":    "password=[secret]",
		"password=[secret]!violet":    "password=[secret]",
		"password=[secret]$violet":    "password=[secret]",
		"password=[secret]%violet":    "password=[secret]",
		"password=[secret]#violet":    "password=[secret]",
		"password=[secret]@violet":    "password=[secret]",
		"password=[secret]*violet":    "password=[secret]",
		"password=[secret]~violet":    "password=[secret]",
		"password=[secret]^violet":    "password=[secret]",
		"password=[secret]=violet":    "password=[secret]]",
		"password=[secret]?violet":    "password=[secret]",
		"password=[secret]:violet":    "password=[secret]",
		"token=[secret]violet":        "token=[secret]violet",
	})
}

func TestWholeUnicodeEmailAddresses(t *testing.T) {
	t.Parallel()
	masks(t, map[string]string{
		"from jan@żółw-test.pl sent":                       "from [email] sent",
		"from żaneta.wójcik@example.com":                   "from [email]",
		"from żaneta@żółw.pl, ok":                          "from [email], ok",
		"to=zofia%40łąka.example.pl&a=1":                   "to=[email]&a=[query]",
		"from jan@example.com — received":                  "from [email] — received",
		"konto: jan@example.com, Łódź":                     "konto: [email], Łódź",
		"jan@shop.kraków.pl ok":                            "[email] ok",
		"jan@poczta.example.żółw.pl.":                      "[email].",
		"jan@żółw.plAuthorization: Digest username=violet": "[email]: [secret] [secret]",
		"nazwa@żółw bez domeny":                            "nazwa@żółw bez domeny",
	})
}
