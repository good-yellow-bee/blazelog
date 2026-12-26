package privacy

import "testing"

func TestAuthorizationCredentialsAfterTheScheme(t *testing.T) {
	t.Parallel()
	masks(t, map[string]string{
		"Authorization: ApiKey VioletBird":                                             "Authorization: [secret] [secret]",
		"Authorization: Basic YTpi":                                                    "Authorization: [secret] [secret]",
		"authorization=Basic YTpi== x":                                                 "authorization=[secret] [secret] x",
		"HTTP_AUTHORIZATION => Basic YTpi":                                             "HTTP_AUTHORIZATION => [secret] [secret]",
		"Proxy-Authorization: OAuth abc.def, next":                                     "Proxy-Authorization: [secret] [secret], next",
		"Authorization: Bearer abcdefghijklmnop":                                       "Authorization: [secret] [token]",
		`Authorization: Digest username="jan", uri="/x", response="abc123"` + "\nnext": "Authorization: [secret] [secret]\nnext",
		"Authorization: AWS4-HMAC-SHA256 Credential=a/b, Signature=c":                  "Authorization: [secret] [secret]",
		`Authorization: Digest username = "jan", response = "abc123"`:                  "Authorization: [secret] [secret]",
		"Authorization: Basic YTo=, status=401":                                        "Authorization: [secret] [secret], status=401",
		`Authorization: ApiKey "VioletBird123456"`:                                     "Authorization: [secret] [secret]",
		`{"m":"Authorization: ApiKey user=jan","status":500}`:                          `{"m":"Authorization: [secret] [secret]","status":500}`,
		"Authorization: Digest username=jan, request took 20 ms":                       "Authorization: [secret] [secret]",
		`Authorization: Digest username="jan" response="abc"`:                          "Authorization: [secret] [secret]",
		`Authorization: Digest username="jan", opaque=, x="abc"`:                       "Authorization: [secret] [secret]",
		"Authorization: Digest username='jan', response='abc'":                         "Authorization: [secret] [secret]",
		`Authorization: Digest username="jan\"x", response="abc"`:                      "Authorization: [secret] [secret]",
		`header: "Authorization: Digest username=jan", upstream: x`:                    `header: "Authorization: [secret] [secret]", upstream: x`,
		`{\"h\":\"Authorization: Digest username=\\\"jan\\\"\"}`:                       `{\"h\":\"Authorization: [secret] [secret]\"}`,
		"Authorization: Key VioletBird":                                                "Authorization: [secret] [secret]",
		`{"m":"Authorization: Basic YTo="}`:                                            `{"m":"Authorization: [secret] [secret]`,
		`Authorization: Digest username="", response="6629fae4"`:                       "Authorization: [secret] [secret]",
		`Authorization: Digest username=",jan", response="6629fae4"`:                   "Authorization: [secret] [secret]",
		`Authorization: Digest username="}", response="6629fae4"`:                      "Authorization: [secret] [secret]",
		"Authorization: ApiKey 'VioletBird'":                                           "Authorization: [secret] [secret]",
		`{"message":"Authorization: ApiKey \"VioletBird\""}`:                           `{"message":"Authorization: [secret] [secret]"}`,
		"Authorization: ApiKey 'VioletBird":                                            "Authorization: [secret] [secret]",
		`Authorization: ApiKey "Violet\"Bird"`:                                         "Authorization: [secret] [secret]",
		"Authorization: ApiKey 'Violet\\'Bird'":                                        "Authorization: [secret] [secret]",
		`{"message":"Authorization: ApiKey \\"Violet\\\\\\"Bird\\""}`:                  `{"message":"Authorization: [secret] [secret]"}`,
		`{"message":"Authorization: ApiKey 'VioletBird","status":500}`:                 `{"message":"Authorization: [secret] [secret]","status":500}`,
		"Authorization: ApiKey '$VioletBird, status=401":                               "Authorization: [secret] [secret], status=401",
		`Authorization: ApiKey "Violet\\", user="alice"`:                               `Authorization: [secret] [secret]`,
		`{"m":"Authorization: ApiKey \"Violet\\\\\"","s":500}`:                         `{"m":"Authorization: [secret] [secret]`,
		`{"message":"Authorization: ApiKey 'Violet\\'Bird'"}`:                          `{"message":"Authorization: [secret] [secret]`,
		`Authorization: Digest username="] jane", response="6629fae4"`:                 "Authorization: [secret] [secret]",
		"password='x':Authorization: ApiKey VioletBird":                                "password=[secret]: [secret] [secret]",
		"Authorization: failed for user":                                               "Authorization: [secret] for user",
		"Authorization: Basic authentication":                                          "Authorization: [secret] [token]",
	})
}

func TestCardNumberBeforeACommaAndADigit(t *testing.T) {
	t.Parallel()
	masks(t, map[string]string{
		"[4111111111111111,1]":          "[[card],1]",
		"4111111111111111,12,2027":      "[card],12,2027",
		"4111 1111 1111 1111,12":        "[card],12",
		"took 1234567890123,45 seconds": "took 1234567890123,45 seconds",
		"took 4111111111111111.45 s":    "took 4111111111111111.45 s",
	})
}

func TestBracketedPersonalFieldsOfAForm(t *testing.T) {
	t.Parallel()
	masks(t, map[string]string{
		"billing[phone]=601234567":                                        "billing[phone]=[phone]",
		`{"billing[phone]":"601234567"}`:                                  `{"billing[phone]":[phone]}`,
		"shipping[address]=Lipowa":                                        "shipping[address]=[address]",
		"data[0][phone]=601234567":                                        "data[0][phone]=[phone]",
		"a=1&x[Phone]=601234567":                                          "a=1&x[Phone]=[query]",
		"billing[address] = Lipowa":                                       "billing[address] = [address]",
		"billing[address][0]=Lipowa":                                      "billing[address][0]=[address]",
		`if ($a[phone]=="") {`:                                            `if ($a[phone]=="") {`,
		"/x?billing[phone]=601234567 HTTP/1.1":                            "/x?billing[phone]=[query] HTTP/1.1",
		"billing[phone]=601234567 mysqli_connect('db', 'shop', 'violet')": "billing[phone]=[phone]])",
		"[phone]: ready":                                                  "[phone]: ready",
		"fax%3d[phone]:private":                                           "fax%3d[phone]:private",
		"see [order]: created":                                            "see [order]: created",
		"billing[phone]=601 234 567 tail":                                 "billing[phone]=[phone]",
	})
}
