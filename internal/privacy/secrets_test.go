package privacy

import "testing"

// masks checks what each text becomes, and that masking the result again changes nothing.
func masks(t *testing.T, cases map[string]string) {
	t.Helper()
	for text, want := range cases {
		got := Default().MaskText(text)
		if got != want {
			t.Errorf("%q\n got %q\nwant %q", text, got, want)
		}
		if again := Default().MaskText(got); again != got {
			t.Errorf("%q masked again became %q", got, again)
		}
	}
}

func TestSecretsUnderBracketedAndSplitKeys(t *testing.T) {
	t.Parallel()
	masks(t, map[string]string{
		`{"login[password]":"violet"}`:                                                     `{"login[password]":[secret]}`,
		`{\"login[password]\":\"violet\"}`:                                                 `{\"login[password]\":[secret]}`,
		`['login[password]' => 'violet']`:                                                  `['login[password]' => [secret]]`,
		`{"user[0][api_key]": "violet", "a":1}`:                                            `{"user[0][api_key]": [secret], "a":1}`,
		"{\"password\":\n  \"violet\"}":                                                    "{\"password\":\n  [secret]}",
		"'token':\r\n'violet'":                                                             "'token':\r\n[secret]",
		"{\"password\"\n:\"violet\"}":                                                      "{\"password\"\n:[secret]}",
		`klient=[secret]':1`:                                                               `klient=[secret]':1`,
		`{"registration[password][first]":"violet"}`:                                       `{"registration[password][first]":[secret]}`,
		`{"user[api_key][0]":"violet"}`:                                                    `{"user[api_key][0]":[secret]}`,
		"session:\n  \"first_name\": \"Zbyszko\"":                                          "session:\n  \"first_name\": [name]",
		"Missing key:\n\"phone\": \"abc 12\"":                                              "Missing key:\n\"phone\": [phone]",
		`login[token]": "lastname": "Wielki"`:                                              `login[token]": "lastname": [name]`,
		`{"user[0][secret]": "violet"}`:                                                    `{"user[0][secret]": [secret]}`,
		`{"login[password][0]": "violet"}`:                                                 `{"login[password][0]": [secret]}`,
		`{\"login[password]\":\"vio\\\":let\"}`:                                            `{\"login[password]\":[secret]}`,
		`password_hash('x') context {"login[password]":"abc):def"}`:                        "[secret]",
		"password_hash('x') {\"a[password]\":\"b)\",\"token\":\n\"violet\"}":               "[secret]",
		`password_hash('x') ['login[password]' => array ("abc)", "violet")]`:               "[secret]",
		"'login[password]' => 'first\nviolet password_hash(\"login[token]\": \"x\") tail'": "[secret]",
		"{\\\"password\\\":\\\"a\nviolet\\\\\\\"let":                                       "{\\\"password\\\":[secret]",
		"password:\nviolet":                                                                "password:\nviolet",
		"[session]: user logged in":                                                        "[session]: user logged in",
		`["session"]: "x"`:                                                                 `["session"]: "x"`,
	})
}

func TestPasswordArgumentsInPHPTraces(t *testing.T) {
	t.Parallel()
	masks(t, map[string]string{
		"#0 db.php(12): PDO->__construct('mysql:host=db', 'shop', 'violet')\n#1 {main}": "#0 db.php(12): PDO->__construct([secret])\n#1 {main}",
		"#0 a.php(1): mysqli->__construct('db', 'shop', 'vio'let)x')":                   "#0 a.php(1): mysqli->__construct([secret])",
		"#0 a.php(1): mysqli->real_connect('db', 'shop', 'violet')":                     "#0 a.php(1): mysqli->real_connect([secret])",
		"#0 a.php(1): mysqli_connect('db', 'shop', 'violet')":                           "#0 a.php(1): mysqli_connect([secret])",
		"#0 a.php(1): mysqli_real_connect(Object(mysqli), 'db', 'shop', 'violet')":      "#0 a.php(1): mysqli_real_connect([secret])",
		"#0 a.php(1): wpdb->__construct('shop', 'violet', 'shop', 'db')":                "#0 a.php(1): wpdb->__construct([secret])",
		"#0 a.php(1): Db\\Adapter->_getPDO('mysql:host=db', 'shop', 'violet', Array)":   "#0 a.php(1): Db\\Adapter->_getPDO([secret])",
		"#0 a.php(1): password_verify('violet', '$2y$10$abc')":                          "#0 a.php(1): password_verify([secret])",
		"#0 a.php(1): password_hash('violet', '2y')":                                    "#0 a.php(1): password_hash([secret])",
		// cut off by the logger
		"#0 a.php(1): PDO->__construct('mysql:host=db', 'shop', 'viol":            "#0 a.php(1): PDO->__construct([secret]",
		"#0 a.php(1): PDO->__construct('db', 'shop', 'viol\n#1 a.php(2): run()":   "#0 a.php(1): PDO->__construct([secret]\n#1 a.php(2): run()",
		`{"trace":"#0 a.php(1): PDO->__construct('db', 'violet')\n#1 b(2): c()"}`: `{"trace":"#0 a.php(1): PDO->__construct([secret])\n#1 b(2): c()"}`,
		"#0 a.php(1): mysqli->connect('db', 'shop', 'violet')":                    "#0 a.php(1): mysqli->connect([secret])",
		"#0 a.php(1): PDO::connect('db', 'shop', 'violet')":                       "#0 a.php(1): PDO::connect([secret])",
		// cut off, with a ")" in the password
		"#0 a.php(1): PDO->__construct('db', 'shop', 'vio)letrest":             "#0 a.php(1): PDO->__construct([secret]",
		"#0 a.php(1): password_verify('vio)let', '$2y$10$ab":                   "#0 a.php(1): password_verify([secret]",
		"#0 a.php(1): mysqli_real_connect(Object(mysqli), 'db', 'shop', 'viol": "#0 a.php(1): mysqli_real_connect([secret]",
		"#0 a.php(1): password_verify('violet) #1abc', '2y')":                  "#0 a.php(1): password_verify([secret])",
		// what follows the call on the same line stays
		"#0 a.php(1): PDO->__construct('violet') #1 b.php(2): run()":         "#0 a.php(1): PDO->__construct([secret]) #1 b.php(2): run()",
		`{"trace":"#0 a(1): PDO->__construct('violet')","msg":"failed (x)"}`: `{"trace":"#0 a(1): PDO->__construct([secret])","msg":"failed (x)"}`,
		`x[password]": mysqli_connect('db', 'shop', 'violet')`:               `x[password]": [secret]])`,
		// nothing to hide
		"#0 a.php(1): PDO->__construct(\n":               "#0 a.php(1): PDO->__construct(\n",
		"mysqli_connect(): (HY000/1045): Access denied":  "mysqli_connect(): (HY000/1045): Access denied",
		"password_hash() expects at least 2 parameters":  "password_hash() expects at least 2 parameters",
		"my_password_hash('x') and xmysqli_connect('y')": "my_password_hash('x') and xmysqli_connect('y')",
	})
}

// An earlier pass must not cut a value that a later rule masks whole.
func TestBracketedKeyKeepsWhatOtherRulesMask(t *testing.T) {
	t.Parallel()
	masks(t, map[string]string{
		`x[token]": 4111 1111 1111 1111`:       `x[token]": [card]`,
		`x[password]': Jan Kowalski`:           `x[password]': [name]`,
		`x[key]' = 00-950 Warszawa`:            `x[key]' = [address]`,
		`x[password]": ul. Długa 5`:            `x[password]": [address]`,
		`x[session]": order #000000123`:        `x[session]": [secret] #[order]`,
		"password:\n \"Jan\nKowalski jan@x.pl": "password:\n [secret]",
	})
}
