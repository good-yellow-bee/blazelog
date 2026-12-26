package privacy

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
)

// fragments are the pieces generated texts are made of: values that are masked, what
// announces them, and what only looks like them. All of them are made up.
var fragments = []string{
	// keys, secrets and what stands around them
	"password", "passwd", "pwd", "secret", "client_secret", "token", "api_key", "api-key", "apikey", "access_key", "private_key",
	"auth", "Authorization", "Bearer", "Basic", "session", "sessionid", "Cookie", "Set-Cookie", "signature", "sig", "key", "PHPSESSID",
	"frontend", "adminhtml", "form_key", "design", "monkey", "PASSWORD", "pa\u017F\u017Fword", "to\u212Aen", "hunter2", "s3cr3t",
	// customer fields
	"firstname", "first_name", "lastName", "middlename", "fullname", "surname", "customer_name", "contact_name", "imie", "imię", "IMIĘ",
	"nazwisko", "street", "street_1", "address", "address_line_2", "postcode", "postal_code", "zip", "zip_code", "city", "ulica",
	"miasto", "kod_pocztowy", "telephone", "telphone", "phone", "phone_number", "mobile_phone", "mobile", "fax", "telefon", "order_id",
	"orderNo", "order_number", "increment_id", "numer_zamowienia", "numer_zamówienia", "billing", "shipping_address", "\u017Ftreet",
	// separators, quotes and containers
	"=", ":", "=>", " => ", "%3D", "%3d", "::", "\"", "'", "\\\"", "\\'", "[", "]", "[0]", "{", "}", "(", ")", "Array", "Array\n(\n",
	"    [", "] => ", "array (", "(object) array(", "\\Foo::__set_state(", "stdClass Object (", ",", ";", "&", "?", "|", "<", ">",
	" ", " ", " ", " ", " ", "\t", "\n", "\r\n", "\f", "\v", "\u00a0", ".", "-", "_", "/", "\\", "+", "#", "@", "%40", "://", "*",
	// phones and numbers
	"+48 601 234 567", "601 234 567", "601-234-567", "(22) 123 45 67", "22 123-45-67", "(555) 123-4567", "555-123-4567", "020 7946 0958",
	"07700 900123", "tel", "tel.", "Tel:", "phone nr", "mobile no.", "kom.", "komórka", "KOMÓRKA", "fax:", "ext. 12", "x34", "wew. 5",
	"601", "234", "567", "12", "345", "6789", "0", "00", "1", "4111 1111 1111 1111", "4111111111111111", "5500-0000-0000-0004",
	"1234567890123", "200", "1234567",
	// addresses of machines
	"203.0.113.7", "10.1.2.3", "256.1.1.1", "Shopware/6.7.17.1", "2001:db8::7334", "fe80::1", "::1", "::ffff:192.0.2.1",
	"2001:0db8:85a3:0000:0000:8a2e:0370:7334", "dead:beef::", ":443", "Db::connect", "10:00:00", "12:34", "aa:bb:cc:dd:ee:ff",
	// e-mails, tokens
	"jan.kowalski@example.com", "a+b@ex.co", "jan%40example.com", "user:pass@host", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.c2lnbmF0dXJl",
	"sk-ant-api03-abcdefghijklmnopqrstuvwx", "ghp_abcdefghijklmnopqrstuvwxyz0123", "xoxb-1234567890-abc", "AKIAIOSFODNN7EXAMPLE",
	"Zq3xK9pL2mN8vB4cR7tY1wE5uI0oA6sD", "catalog_category_product_index_store1",
	// orders
	"order", "Order", "orders", "ORDER", "zamówienie", "Zamówienia", "ZAMÓWIENIU", "zam.", "increment id", "no", "nr", "number", "numer", "id",
	"#000000123", "2-000000125", "/order_id/321/", "/order-received/4321/",
	// streets, postcodes, names
	"ul.", "al.", "os.", "pl.", "aleja", "osiedle", "plac", "Świętokrzyska", "12/4", "m. 3", "Baker", "Street", "St.", "Road", "Ave",
	"221B", "15E148", "00-950", "31-", "Warszawa", "SW1A 1AA", "M1 1AE", "Mr", "Mrs.", "Dr", "Pan", "Pani", "Państwo", "customer",
	"klient", "Buyer", "kupujący", "Jan", "Kowalski", "Anna", "Nowak-Kowalska", "O'Brien", "Łukasz", "Żółć",
	// text of logs
	"Invalid value of \"", "\" provided for the ", " field", "ERROR:", "main.INFO:", "[request_id:a1b2c3d4e5f60718293a]", "client:",
	"GET", "POST", "\"GET /", " HTTP/1.1\"", "[22/Dec/2026:10:00:00 +0000]", "2026-12-22T10:00:00Z", " - ", "Mozilla/5.0", "Mobile/15E148",
	"Safari/604.1", "not", "is", "missing", "failed", "payment", "sku=24-MB01", "a", "b", "x", "Z", "é", "\x00", "\xff",
	"\u017F", "\u212A",
	// whole constructs, which chance rarely builds
	"[password] => ", "    [telephone] => ", "[pass:Foo\\Bar:private] => ", "[street:protected] => ", "?email=", "&q=", "&t=[query]", "?a=[email]&b=",
}

// realistic are made-up lines of the log formats, and dumps and requests that carry values.
var realistic = []string{
	`203.0.113.17 - - [22/Dec/2026:10:00:00 +0000] "GET /catalog/product/view/id/4821?email=jan.kowalski@example.com&zip=00-950 HTTP/1.1" 200 12345 "https://shop.example/kategoria/buty-" "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1"`,
	`198.51.100.4 - jan [22/Dec/2026:10:00:00 +0100] "POST /index.php?controller=order&id_order=7&token=abc123def HTTP/1.1" 302 512 "-" "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0"`,
	`2026/12/22 10:00:00 [error] 1234#0: *5678 open() "/var/www/html/pub/media/a.jpg" failed (2: No such file or directory), client: 203.0.113.7, server: shop.example, request: "GET /media/a.jpg HTTP/1.1", host: "shop.example"`,
	`[Tue Dec 22 10:00:00.123456 2026] [php:error] [pid 1234:tid 139] [client 2001:db8::7334:51234] PHP Fatal error:  Uncaught Error: getId() on null in /var/www/html/src/Cart.php:42, referer: https://shop.example/cart?phone=601234567`,
	`[2026-12-22T10:00:00.123456+00:00] main.CRITICAL: Invalid value of "abc" provided for the firstname field {"order_id":"000000123","customer_email":"jan.kowalski@example.com","billing":{"street":["ul. Świętokrzyska 12/4"],"telephone":"+48 601 234 567","postcode":"00-950"}} []`,
	"*ERROR* \tv8.2.9\t2026/12/22 - 20:50:04: Order #1234 of customer Jan Kowalski (Mr. John Smith, 221B Baker Street, SW1A 1AA) failed at line 42",
	`2026-12-22T10:00:00+00:00 CRITICAL Order 1234 not paid for Jan Kowalski <jan@example.com> CONTEXT: {"order_id":1234,"billing_phone":"(555) 123-4567","password":"hunter2"}`,
	`[22-Dec-2026 10:00:00 UTC] PHP Warning:  Undefined array key "billing_phone", tel. 22 123 45 67, card 4111 1111 1111 1111, Authorization: Bearer abcdefghijklmnop.qrstu`,
	"[22-Dec-2026 10:00:00 UTC] PHP Fatal error:  Uncaught PDOException in db.php:12\nStack trace:\n#0 db.php(12): PDO->__construct('mysql:host=db', 'jan', 'hunter2')\n#1 index.php(8): Db::connect()\n#2 {main}",
	"Array\n(\n    [firstname] => Jan\n    [password:protected] => hunter2\n    [api_key:Foo\\Bar:private] => Array\n        (\n            [0] => s3cr3t\n        )\n    [telephone] => 601 234 567\n    [street] => Array\n        (\n            [0] => Długa 5\n        )\n)\nphone: 601-234-567 x",
	`Customer::__set_state(array('email' => 'jan@example.com', 'lastname' => 'Kowalski', 'token' => 'Zq3xK9pL2mN8vB4cR7tY1wE5uI0oA6sD'))`,
	`{\"password\":\"hunter2\",\"first_name\":\"Jan\"} login[password]=abc&billing[city]=Warszawa&t=[query]&e=[email]`,
}

// generated is the text number n: the same on every run and machine.
func generated(n int) string {
	r := rand.New(rand.NewPCG(uint64(n), 0x626c617a65))
	var b strings.Builder
	for range 1 + r.IntN(40) {
		switch r.IntN(12) {
		case 0:
			fmt.Fprint(&b, r.IntN(1_000_000))
		case 1:
			b.WriteByte(byte(32 + r.IntN(95)))
		default:
			b.WriteString(fragments[r.IntN(len(fragments))])
		}
		if r.IntN(3) == 0 {
			b.WriteByte(' ')
		}
	}
	text := b.String()
	if n%1000 == 999 { // a long line
		text = strings.Repeat(text+" ", 1+3000/(len(text)+1)) + text
	}
	return text
}

// maskedByAllWays is every output a caller can get for the text.
func maskedByAllWays(m *Masker, text string) string {
	user, message := text, text
	MaskRemoteUser(map[string]any{}, &user)
	MaskRemoteUser(map[string]any{"remote_user": "jan"}, &message)
	return fmt.Sprintf("%q %q %q %q %q",
		m.MaskText(text),
		m.MaskValue(map[string]any{text: text, "list": []any{text}}),
		user, message,
		m.SafeCut(text, len(text)/2))
}

const (
	generatedCount = 4_000
	generatedBlock = 1000
)

var updateGolden = flag.Bool("update", false, "rewrite testdata/generated.sha256")

// TestGeneratedTextsAreMaskedAsRecorded fails when a change masks any generated text in
// another way. After a change of what is masked, run it with -update.
func TestGeneratedTextsAreMaskedAsRecorded(t *testing.T) {
	const path = "testdata/generated.sha256"
	var got []string
	sum := sha256.New()
	for _, text := range realistic {
		sum.Write([]byte(maskedByAllWays(Default(), text)))
	}
	got = append(got, hex.EncodeToString(sum.Sum(nil)))
	for block := 0; block < generatedCount; block += generatedBlock {
		sum := sha256.New()
		for n := block; n < block+generatedBlock; n++ {
			sum.Write([]byte(maskedByAllWays(Default(), generated(n))))
		}
		got = append(got, hex.EncodeToString(sum.Sum(nil)))
	}
	if *updateGolden {
		if err := os.WriteFile(path, []byte(strings.Join(got, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	for block, sum := range got {
		if !lines.Scan() || lines.Text() != sum {
			if block == 0 {
				t.Error("the realistic lines are not masked as recorded")
				continue
			}
			t.Errorf("texts %d to %d are not masked as recorded", (block-1)*generatedBlock, block*generatedBlock-1)
		}
	}
	if lines.Scan() || lines.Err() != nil {
		t.Errorf("%s holds more than the %d sums of this test: %v", path, len(got), lines.Err())
	}
}
