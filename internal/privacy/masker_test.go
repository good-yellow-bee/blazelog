package privacy

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestMaskingReplacesPersonalDataAndSecrets(t *testing.T) {
	m := Default()
	cases := []struct {
		raw         string
		placeholder string
	}{
		{"mail jan.kowalski@example.com now", Email},
		{"?u=jan%40example.com&x=1", Email},
		{"from 203.0.113.7:443", IP},
		{"peer 2001:db8::7334 left", IP},
		{"peer fe80::1 left", IP},
		{"addr 2001:0db8:85a3:0000:0000:8a2e:0370:7334", IP},
		{"Authorization: Bearer abcdefghijklmnop.qrstu", Token},
		{"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.c2lnbmF0dXJl", Token},
		{"/cb?password=hunter2&sku=1", Secret},
		{`{"api_key": "abc"}`, Secret},
		{"client_secret: s3cr3t", Secret},
		{"key sk-ant-api03-abcdefghijklmnopqrstuvwx", Token},
		{"gh ghp_abcdefghijklmnopqrstuvwxyz0123", Token},
		{"aws AKIAIOSFODNN7EXAMPLE", Token},
		{"id Zq3xK9pL2mN8vB4cR7tY1wE5uI0oA6sD end", Token},
		{"card 4111 1111 1111 1111 ok", Card},
		{"card 4111-1111-1111-1111 ok", Card},
		{"card 4111111111111111 ok", Card},
		{"failed for card 4111111111111111.", Card},
		{"pan_4111111111111111", Card},
		{"remote ip:10.1.2.3 refused", IP},
		{"REMOTE_ADDR:192.168.1.10", IP},
		{"client [::ffff:203.0.113.7]:443", IP},
		{"Cookie: PHPSESSID=abc123; frontend=kq3h9s0d8f7g6h5j4k3l2m1n0p", Secret},
		{"Set-Cookie: frontend=kq3h9s0d8f7g6h5j4k3l2m1n0p; path=/", Secret},
		{"https://user:hunter2@host/x", Secret},
		{"token%3Dabcdef123456", Secret},
		{"peer dead:beef::abcd left", IP},
		{"api_key=[s3cr3tvalue]", Secret},
		{`"password": ["hunter2"] y`, Secret},
		{`api_key=["a]b-secret"] y`, Secret},
	}

	canaries := []string{
		"jan", "203.0.113", "2001:", "fe80", "abcdefghijklmnop", "hunter2", "abc\"",
		"s3cr3t", "sk-ant", "ghp_", "AKIA", "Zq3x", "4111", "10.1.2.3", "192.168",
		"kq3h9", "abc123", "abcdef123", "dead:beef", "s3cr3tvalue", "b-secret",
	}

	for _, tc := range cases {
		got := m.MaskText(tc.raw)
		if !strings.Contains(got, tc.placeholder) {
			t.Errorf("MaskText(%q) = %q, want placeholder %q", tc.raw, got, tc.placeholder)
		}
		for _, word := range canaries {
			if strings.Contains(tc.raw, word) && strings.Contains(got, word) {
				t.Errorf("MaskText(%q) = %q, leaked canary %q", tc.raw, got, word)
			}
		}
	}
}

func TestTokenAndSecretStaySeparate(t *testing.T) {
	m := Default()
	for _, raw := range []string{
		"Bearer abcdefghijklmnop.qrstu",
		"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.c2lnbmF0dXJl",
		"key sk-ant-api03-abcdefghijklmnopqrstuvwx",
		"id Zq3xK9pL2mN8vB4cR7tY1wE5uI0oA6sD end",
	} {
		if got := m.MaskText(raw); !strings.Contains(got, Token) || strings.Contains(got, Secret) {
			t.Errorf("MaskText(%q) = %q, want [token] without [secret]", raw, got)
		}
	}
	for _, raw := range []string{
		"password=hunter2",
		`{"api_key": "abc"}`,
		"client_secret: s3cr3t",
	} {
		if got := m.MaskText(raw); !strings.Contains(got, Secret) || strings.Contains(got, Token) {
			t.Errorf("MaskText(%q) = %q, want [secret] without [token]", raw, got)
		}
	}
}

func TestLeadingRequestIDPreserved(t *testing.T) {
	m := Default()
	cases := []struct {
		raw  string
		want string
	}{
		{
			"[request_id:a1b2c3d4e5f60718293a] Payment failed for jan.kowalski@example.com",
			"[request_id:a1b2c3d4e5f60718293a] Payment failed for [email]",
		},
		{
			"[request_id:0123456789abcdef0123] token Zq3xK9pL2mN8vB4cR7tY1wE5uI0oA6sD password=hunter2",
			"[request_id:0123456789abcdef0123] token [token] password=[secret]",
		},
		{
			"[request_id:AABBCCDDEEFF00112233] SQLSTATE[23000]: Duplicate entry",
			"[request_id:AABBCCDDEEFF00112233] SQLSTATE[23000]: Duplicate entry",
		},
	}
	for _, tc := range cases {
		if got := m.MaskText(tc.raw); got != tc.want {
			t.Errorf("MaskText(%q) =\n  %q\nwant:\n  %q", tc.raw, got, tc.want)
		}
	}
}

func TestCustomerDataIsMasked(t *testing.T) {
	m := Default()
	cases := []struct {
		raw         string
		placeholder string
		gone        string
	}{
		// phones
		{"tel. +48 601 234 567 bad", Phone, "601"},
		{"call +48601234567 now", Phone, "601234567"},
		{"phone 601-234-567 x", Phone, "601-234"},
		{"nr 601 234 567 x", Phone, "601 234"},
		{"biuro (22) 123 45 67 x", Phone, "123 45"},
		{"biuro 22 123 45 67 x", Phone, "123 45"},
		{"uk +44 20 7946 0958 x", Phone, "7946"},
		{"uk 020 7946 0958 x", Phone, "7946"},
		{"uk 07700 900123 x", Phone, "900123"},
		{"us (555) 123-4567 x", Phone, "123-4567"},
		{"us 555-123-4567 x", Phone, "123-4567"},
		{"Telefon: 601234567, kod", Phone, "601234567"},
		// order numbers
		{"Order #000000123 failed", Order, "000000123"},
		{"WooCommerce order #1234 paid", Order, "1234"},
		{"order 100000045 stuck", Order, "100000045"},
		{"Zamówienie nr 000000124 anulowane", Order, "124"},
		{"zamówienia #57 brak", Order, "#57"},
		{"Order ID: 2-000000125 x", Order, "000000125"},
		{"/sales/order/view/order_id/321/ x", Order, "321"},
		{"/checkout/order-received/4321/ x", Order, "4321"},
		// street addresses and postcodes
		{"ul. Świętokrzyska 12/4, Warszawa", Address, "Świętokrzyska"},
		{"al. Jana Pawła II 15 m. 3 x", Address, "Pawła"},
		{"ulica 3 Maja 7 x", Address, "Maja"},
		{"os. Na Skarpie 4 x", Address, "Skarpie"},
		{"00-950 Warszawa, PL", Address, "00-950"},
		{"80-180 Gdańsk x", Address, "Gdańsk"},
		{"221B Baker Street, London", Address, "Baker"},
		{"10 Downing St. x", Address, "Downing"},
		{"London NW1 6XE x", Address, "NW1 6XE"},
		// names
		{"for Zofia Łukasiewicz now", Name, "Łukasiewicz"},
		{"dla Małgorzata Żółć-Wiśniewska x", Name, "Żółć"},
		{"Jędrzej Brzęczyszczykiewicz x", Name, "Brzęczyszczykiewicz"},
		{"by John Smith x", Name, "Smith"},
		{"Pani Kowalska x", Name, "Kowalska"},
		{"Mr. Thompson x", Name, "Thompson"},
		{"customer Bogumił Wrzesień x", Name, "Wrzesień"},
		{"klient Teofil Ćwik x", Name, "Ćwik"},
		{"Grzegorz Brzęk <g.b@example.com>", Name, "Brzęk"},
		// named fields
		{`{"firstname": "Łucja", "lastname": "Ćwiek"}`, Name, "Ćwiek"},
		{"billing_first_name=Ola&billing_phone=601234567", Name, "Ola"},
		{"billing_first_name=Ola&billing_phone=601234567", Phone, "601234567"},
		{`{"customerLastname":"Nowak"}`, Name, "Nowak"},
		{`"telephone": "601 234 567"`, Phone, "601"},
		{"[street] => ul. Świętokrzyska 12/4\n", Address, "Świętokrzyska"},
		{"'postcode' => '00-950',", Address, "00-950"},
		{`"city":"Kraków"`, Address, "Kraków"},
		{`"shipping_address_1": "1 High Road"`, Address, "High"},
		{"increment_id=000000126 x", Order, "126"},
		{`"order_id": 77`, Order, "77"},
		{`Invalid value of "Kowalski" provided for the lastname field.`, Name, "Kowalski"},
		// URL query values
		{"GET /catalogsearch/result/?q=Jan+Kowalski&p=2 500", Query, "Kowalski"},
	}

	for _, tc := range cases {
		got := m.MaskText(tc.raw)
		if !strings.Contains(got, tc.placeholder) || strings.Contains(got, tc.gone) {
			t.Errorf("MaskText(%q) = %q, want %q and without %q", tc.raw, got, tc.placeholder, tc.gone)
		}
	}
}

func TestMustNotBeMaskedTable(t *testing.T) {
	m := Default()
	// Class names, file paths, line numbers, versions, SQL error codes, times,
	// existing placeholders, request_id, and stack traces from all sample files.
	kept := []struct {
		name string
		text string
	}{
		{"php_class_and_method", `Magento\Catalog\Model\Product::getIdentities() Bad::add`},
		{"timestamp_and_date", "at 06:28:56 on 2026-12-01 +01:00"},
		{"sku_and_qty", "SKU 24-MB01 qty 3"},
		{"file_path_and_line", "vendor/magento/module-catalog/Model/Product.php:2410"},
		{"double_colon", "Foo::bar() at ::"},
		{"existing_placeholders_core", "masked [secret] [token] [email] [ip] [card] stay"},
		{"existing_placeholders_personal", "masked [name] [address] [phone] [order] [query] stay"},
		{"hex_words_with_colons", "add:bad:: face"},
		{"sqlstate_integrity", "SQLSTATE[23000]: Integrity constraint violation: 1062 Duplicate entry '24-MB01-1'"},
		{"sqlstate_column", "Unknown column 'e.name' in 'field list' code 42S22"},
		{"memory_exhausted", "Allowed memory size of 134217728 bytes exhausted (tried to allocate 20480 bytes)"},
		{"product_url", "GET /checkout/cart/add/product/42/ 500"},
		{"magento_order_class", `Magento\Sales\Model\Order->place() Customer Repository`},
		{"rows_range", "rows 10-100 of 500"},
		{"sort_order_short", "sort_order 2"},
		{"sort_order_space", "sort order 2 invalid"},
		{"orders_short_count", "Orders 5 failed"},
		{"customer_address_type", "Customer Address Save failed"},
		{"capacity_flags", "capacity: 5 gzip=1 is_mobile=1"},
		{"max_retries", "Max Retries exceeded for Magento Catalog"},
		{"php_fatal_path", "PHP Fatal error: Uncaught Error in /var/www/x.php:12"},
		{"stripe_error_code", "Stripe error card_declined (402)"},
		{"ul_without_name", "ul. lub al. bez nazwy"},
		{"carol_singer_bot", "Carol Singer Bot"},
		{"versions", "Apache/2.4.57 (Debian) PHP/8.3.4 nginx/1.20.2 PrestaShop/8.2.9 Shopware/6.7.17.1"},
		{"leading_request_id", "[request_id:a1b2c3d4e5f60718293a] Area code is not set"},
		// Representative stack traces across supported platforms:
		{"sample_apache_2457_trace", "PHP Fatal error:  Uncaught BenchException: sample error in /var/www/html/err.php:4\nStack trace:\n#0 /var/www/html/err.php(8): deep('sample...')\n#1 {main}\n  thrown in /var/www/html/err.php on line 4"},
		{"sample_apache_prestashop_trace", "PHP Fatal error:  Uncaught PDOException: SQLSTATE[42S02]: Base table or view not found: 1146 Table 'ps8.missing_table' doesn't exist in /var/www/html/classes/db/DbPDO.php:151\nStack trace:\n#0 /var/www/html/classes/db/DbPDO.php(151): PDO->query('SELECT nope FRO...')\n#1 /var/www/html/classes/db/Db.php(377): DbPDOCore->_query('SELECT nope FRO...')\n#2 /var/www/html/classes/db/Db.php(614): DbCore->query('SELECT nope FRO...')\n#3 /var/www/html/bl.php(6): DbCore->executeS('SELECT nope FRO...')\n#4 {main}\n  thrown in /var/www/html/classes/db/DbPDO.php on line 153"},
		{"sample_magento_237_trace", `[2026-12-22 21:30:02] main.CRITICAL: Zażółć gęślą jaźń {"exception":"[object] (RuntimeException(code: 0): Zażółć gęślą jaźń at /capture/magento.php:17, LogicException(code: 0): previous cause at /capture/magento.php:17)"} []`},
		{"sample_magento_246_trace", "[2026-12-22T21:32:19.422389+00:00] main.CRITICAL: LogicException: previous cause in /capture/magento.php:17\nStack trace:\n#0 /capture/magento.php(22): deep('sample')"},
		{"sample_magento_248_trace", "[2026-12-22T21:32:42.836609+00:00] main.CRITICAL: RuntimeException: boom in /var/www/html/vendor/magento/framework/App/State.php:149\n#0 /var/www/html/vendor/magento/module-catalog/Model/ProductRepository.php(241): State->getAreaCode()\n#1 {main}"},
		{"sample_prestashop_8_9_trace", "[2026-12-22T19:53:40+00:00] app.CRITICAL: Uncaught PHP Exception PrestaShopException: SQLSTATE[42S02] at /var/www/html/classes/db/DbPDO.php line 153"},
		{"sample_shopware_67_trace", `[2026-12-22T19:58:45.078718+00:00] request.CRITICAL: Uncaught PHP Exception Doctrine\DBAL\Exception\TableNotFoundException: "SQLSTATE[42S02]: Base table or view not found: 1146 Table 'shopware.sales_channel_domain' doesn't exist" at /var/www/html/vendor/doctrine/dbal/src/Driver/API/MySQL/ExceptionConverter.php:51`},
		{"sample_woocommerce_11_trace", `2026-12-22T19:53:38+00:00 CRITICAL Uncaught RuntimeException: Zażółć gęślą jaźń in /var/www/html/wp-content/mu-plugins/bl.php:3 CONTEXT: {"error":{"type":1,"file":"/var/www/html/wp-content/mu-plugins/bl.php","line":3},"remote-logging":true,"backtrace":["#0 /var/www/html/wp-includes/class-wp-hook.php(369): {closure}()","#1 /var/www/html/wp-includes/class-wp-hook.php(393): WP_Hook->apply_filters()","#8 {main}"]}`},
		{"sample_wordpress_72_trace", "[22-Dec-2026 19:54:27 UTC] PHP Fatal error:  Uncaught RuntimeException: Zażółć gęślą jaźń in /var/www/html/wp-content/mu-plugins/bl.php:3\nStack trace:\n#0 /var/www/html/wp-includes/class-wp-hook.php(369): {closure}('')\n#1 /var/www/html/wp-includes/class-wp-hook.php(393): WP_Hook->apply_filters(NULL, Array)\n#8 {main}\n  thrown in /var/www/html/wp-content/mu-plugins/bl.php on line 3"},
		{"sample_php_84_trace", "[22-Dec-2026 19:50:04 UTC] PHP Warning:  Undefined variable $undefinedVar in /var/www/html/err.php on line 5"},
		{"sample_php_fpm_84_trace", "[22-Dec-2026 19:50:04] WARNING: [pool www] child 17 said into stderr: \"NOTICE: PHP message: PHP Fatal error: Uncaught Error in /var/www/html/index.php:17\""},
		{"sample_nginx_error_trace", "2026/12/22 19:50:04 [error] 12#12: *1 FastCGI sent in stderr: \"PHP message: PHP Fatal error: Uncaught RuntimeException in /var/www/html/index.php:42\" while reading response header from upstream"},
	}

	for _, tc := range kept {
		t.Run(tc.name, func(t *testing.T) {
			if got := m.MaskText(tc.text); got != tc.text {
				t.Errorf("falsely masked:\n  in:  %q\n  out: %q", tc.text, got)
			}
		})
	}
}

func TestMaskValueNested(t *testing.T) {
	m := Default()
	input := map[string]any{
		"context": map[string]any{
			"Password": "x",
			"list":     []any{"a@b.pl"},
			"a@b.pl":   1,
		},
		"n":        5,
		"cc":       4111111111111111,
		"frontend": "kq3h9s0d8f7g6h5j4k3l2m1n0p",
		"time":     1733011200000,
		"nul":      "a\x00b",
		"billing": map[string]any{
			"first_name": "Zofia",
			"last_name":  "Łukasiewicz",
			"phone":      601234567,
			"address_1":  "ul. Długa 5",
			"postcode":   "00-950",
			"city":       "Warszawa",
		},
		"order_id":           1234,
		"sku":                "24-MB01",
		"qty":                2,
		"name":               "Bag",
		"customer[lastname]": "Ćwik",
		"street[0]":          "Długa 5",
		"zip":                false,
		"fax":                nil,
		"billing_address":    map[string]any{"city": "Kraków", "region_id": 12},
	}

	want := map[string]any{
		"context": map[string]any{
			"Password": Secret,
			"list":     []any{Email},
			Email:      1,
		},
		"n":        5,
		"cc":       Card,
		"frontend": Secret,
		"time":     1733011200000,
		"nul":      "ab",
		"billing": map[string]any{
			"first_name": Name,
			"last_name":  Name,
			"phone":      Phone,
			"address_1":  Address,
			"postcode":   Address,
			"city":       Address,
		},
		"order_id":           Order,
		"sku":                "24-MB01",
		"qty":                2,
		"name":               "Bag",
		"customer[lastname]": Name,
		"street[0]":          Address,
		"zip":                false,
		"fax":                nil,
		"billing_address":    Address,
	}

	got := m.MaskValue(input)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("MaskValue mismatch:\n  got:  %#v\n  want: %#v", got, want)
	}
}

func TestDiagnosticTextAroundNamedFieldsStays(t *testing.T) {
	m := Default()
	cases := []struct {
		raw  string
		want string
	}{
		{"phone 020 7946 0003: error card_declined (402)", "phone [phone]: error card_declined (402)"},
		{"[street] => Wiejska 4", "[street] => [address]"},
		{`Magento\Customer\Model\Address::validate failed`, `Magento\Customer\Model\Address::validate failed`},
		{"order_id=345 payment failed for SKU 24-MB01", "order_id=[order] payment failed for SKU 24-MB01"},
		{"lastname: Kowalski not valid", "lastname: [name] not valid"},
		{"bind address: already in use", "bind address: already in use"},
		{"full_name: jan kowalski is too long", "full_name: [name] is too long"},
		{"street: aleja niepodległości 12 apt 3 missing", "street: [address] missing"},
		{"city: zielona góra, zip=65-001", "city: [address], zip=[address]"},
		{"firstname: jan lastname: kowalski", "firstname: [name] lastname: [name]"},
		{"telephone: +48 601 234 567 failed twice", "telephone: [phone] failed twice"},
		{"street: Hoża 5 | city: Kraków", "street: [address] | city: [address]"},
		{`Invalid value of "abc" provided for the sku field.`, `Invalid value of "abc" provided for the sku field.`},
		{"full_name=Teofil Ćwik sku=24-MB01 status: failed", "full_name=[name] sku=24-MB01 status: failed"},
		{"phone: 601 234 ext 582 failed", "phone: [phone] failed"},
		{"telefon: 601 234 wew. 582 failed", "telefon: [phone] failed"},
		{"tel. 601234567 ext 582", "tel. [phone]"},
		{"+48 601 234 567 ext. 582", "[phone]"},
		{"phone: 601 234 x 3 attempts failed", "phone: [phone] x 3 attempts failed"},
	}

	for _, tc := range cases {
		if got := m.MaskText(tc.raw); got != tc.want {
			t.Errorf("MaskText(%q) =\n  %q\nwant:\n  %q", tc.raw, got, tc.want)
		}
	}
}

func TestSecretsInPHPAndJSONContainers(t *testing.T) {
	m := Default()
	trace := "\n#0 /var/www/Api.php(12)\nSQLSTATE[42S02] SKU-42"
	cases := []struct {
		raw  string
		want string
	}{
		{`'password' => 'PrivateMarker', 'sku' => 'S'`, `'password' => [secret], 'sku' => 'S'`},
		{`"api_key" => "Private\"Marker"`, `"api_key" => [secret]`},
		{"password => PrivateMarker", "password => [secret]"},
		{"'password' => \n  array (\n    0 => 'a)',\n    1 => 'PrivateMarker',\n  ),", "'password' => \n  [secret]"},
		{"'token' => ['a', 'PrivateMarker'],", "'token' => [secret]"},
		{`password={"a":"PrivateMarker"}`, "password=[secret]"},
		{"{\"session\": {\n \"a\": {\"b\": \"}\"},\n \"c\": \"PrivateMarker\"\n}}", `{"session": [secret]`},
		{"[password] => Private Marker", "[password] => [secret]"},
		{"[password] => Array\n(\n    [0] => a\n    [1] => PrivateMarker\n)\n", "[password] => [secret]\n"},
		{"login[password]=PrivateMarker&p=2", "login[password]=[secret]&p=[query]"},
		{"password[0][a]=PrivateMarker", "password[0][a]=[secret]"},
		{"login[password]%3DPrivateMarker", "login[password]%3D[secret]"},
		{"[password] => \n[sku] => S", "[password] => \n[sku] => S"},
		{"[password] => [email] ", "[password] => [email] "},
		{"password: [email] sent", "password: [email] sent"},
		{"'key' =>", "'key' =>"},
		{"token => lastname => PrivateMarker", "token => lastname => [name]"},
		{"[session]: user logged in", "[session]: user logged in"},
	}

	for _, tc := range cases {
		got := m.MaskText(tc.raw + trace)
		if got != tc.want+trace {
			t.Errorf("MaskText(%q) =\n  %q\nwant:\n  %q", tc.raw, got, tc.want+trace)
		}
	}
}

func TestCustomPatterns(t *testing.T) {
	m, err := New([]CustomPattern{
		{Name: "pesel", Pattern: `\bPESEL:\d{11}\b`, Replacement: "[pesel]"},
		{Name: "default-repl", Pattern: `\bNIP-\d{10}\b`},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got := m.MaskText("customer PESEL:90010112345 NIP-1234567890 mail a@example.com")
	want := "customer [pesel] [secret] mail [email]"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	if _, err := New([]CustomPattern{{Name: "bad", Pattern: "[unclosed"}}); err == nil {
		t.Error("expected error for invalid regex")
	}
	if _, err := New([]CustomPattern{{Name: "empty"}}); err == nil {
		t.Error("expected error for empty pattern")
	}
}

func TestSecurityReviewRegressions(t *testing.T) {
	m := Default()
	cases := []struct {
		name string
		raw  string
		want string
		gone string
	}{
		{"card_after_date", "2026-01-15 4532-0151-1283-0366", Card, "4532"},
		{"card_after_number", "12345 4532 0151 1283 0366", Card, "4532"},
		{"short_sk_key", "sk-abcdefghijkl", Token, "abcdefghijkl"},
		{"short_xoxb_key", "xoxb-abcdefghij", Token, "abcdefghij"},
		{"all_alpha_ghp", "ghp_aaaaaaaaaaaaaaaaaaaa", Token, "ghp_"},
		{"all_alpha_akia", "AKIAABCDEFGHIJKLMNOP", Token, "AKIA"},
		{"ipv4_in_url_path", "GET /api/ip/203.0.113.7/status 200", IP, "203.0.113.7"},
		{"second_name_in_run", "From Anna Kowalska To Jan Nowak", Name, "Nowak"},
		{"digit_suffixed_personal_field", "street1:123", Address, "123"},
		{"escaped_json_password", `{\"password\":\"hunter2-escaped\"}`, Secret, "hunter2-escaped"},
		{"escaped_json_firstname", `{\"firstname\":\"Łucja\"}`, Name, "Łucja"},
		{"ipv4_trailing_period", "refused by 203.0.113.7.", IP, "203.0.113.7"},
		{"card_before_date", "4111111111111111 2026-12-22", Card, "4111"},
		{"ipv6_trailing_colon", "2001:db8::1: Connection refused", IP, "2001:db8"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := m.MaskText(tc.raw)
			if !strings.Contains(got, tc.want) || strings.Contains(got, tc.gone) {
				t.Errorf("MaskText(%q) = %q, want %q without %q", tc.raw, got, tc.want, tc.gone)
			}
		})
	}

	// Bracketed secret keys in structured maps
	masked := m.MaskFields(map[string]any{
		"login[password]": "hunter2",
		"auth[token]":     "tok123",
		"cookie[0]":       "sess=abc",
	})
	for _, k := range []string{"login[password]", "auth[token]", "cookie[0]"} {
		if masked[k] != Secret {
			t.Errorf("MaskFields[%q] = %#v, want [secret]", k, masked[k])
		}
	}
}

// Time must grow with the length of the input, not faster: one full input is compared
// with four quarter inputs on the same machine. Linear gives about 1, purely
// quadratic about 4; above 2.5 fails, unless the full input takes 20ms or less.
func TestLinearTimeOnHostileInputs(t *testing.T) {
	m := Default()
	inputs := []struct {
		head, unit string
		count      int
		tail       string
	}{
		{"", "a-", 8000, "1"},
		{"", "x", 32000, ""},
		{"", "a.", 8000, "@b.pl"},
		{"", "ul. ", 4000, ""},
		{"", "Anna ", 4000, ""},
		{"", "+4", 8000, ""},
		{"", "order ", 4000, ""},
		{"", "1 ", 10000, ""},
		{"", "a=", 8000, "?"},
		{`street: [`, `"\`, 4000, ""},
		{`password=`, `[`, 4000, ""},
		{"?", "a", 8000, "street=x"},
		{"", "a", 8000, "password=x"},
		{"a=1 ", "?", 16000, ""},
		{"a=1 ", "?", 16000, "= "},
		{"a=1 city", "[city]", 800, ""},
		{"", "password=x ", 1500, ""},
		{"password", "[a]", 4000, ""},
		{"", "\"password\"\n", 1500, ""},
		{"", "password_hash(a\n#", 1000, ""},
	}
	for i, in := range inputs {
		full := in.head + strings.Repeat(in.unit, in.count) + in.tail
		quarter := in.head + strings.Repeat(in.unit, in.count/4) + in.tail
		// Noise only adds time, so each side keeps its own best: a slow quarter
		// run must not excuse the full one. A busy machine gets more tries.
		small, large := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)
		for try := 1; try <= 10; try++ {
			start := time.Now()
			for range 4 {
				_ = m.MaskText(quarter)
			}
			small = min(small, time.Since(start))
			start = time.Now()
			_ = m.MaskText(full)
			large = min(large, time.Since(start))
			// Below 20ms a single pause decides the ratio; stop retrying a very
			// slow sample so the test reports it instead of hitting the timeout.
			if large <= 20*time.Millisecond || large > 5*time.Second || try >= 3 && large <= small*5/2 {
				break
			}
		}
		if large > max(20*time.Millisecond, small*5/2) {
			t.Errorf("hostile input %d: %v for the full input, %v for four quarters", i, large, small)
		}
	}
}

func BenchmarkMaskText(b *testing.B) {
	m := Default()
	lines := []string{
		`[2026-12-22T10:00:00+00:00] main.ERROR: Payment failed for jan.kowalski@example.com from 203.0.113.7 order #000000123`,
		`[2026-12-22T10:00:01+00:00] main.INFO: Cache warmed in 12ms for catalog_product_entity`,
		`203.0.113.7 - - [22/Dec/2026:10:00:00 +0000] "GET /checkout/cart?email=jan@example.com&p=2 HTTP/1.1" 200 1234 "-" "Mozilla/5.0"`,
		`SQLSTATE[23000]: Integrity constraint violation: 1062 Duplicate entry '24-MB01-1' for key 'PRIMARY'`,
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.MaskText(lines[i%len(lines)])
	}
}

func TestFieldsAreMaskedWhateverTheirName(t *testing.T) {
	t.Parallel()
	canaries := []string{
		"jan.kowalski@example.com", "203.0.113.7", "2001:db8::7", "601 234 567",
		"000000123", "4111111111111111", "hunter2", "Zq3xK9pL2mN8vB4cR7tY1wE5uI0oA6sD",
	}
	values := map[string]any{
		"http_x_forwarded_for": "203.0.113.7, 2001:db8::7",
		"client_ip":            "203.0.113.7",
		"remote_addr":          "2001:db8::7",
		"request":              "POST /pay?email=jan.kowalski@example.com&password=hunter2 HTTP/1.1",
		"context_text": `{"password":"hunter2","email":"jan.kowalski@example.com","order_id":"000000123",` +
			`"cc":"4111111111111111","phone":"+48 601 234 567","ip":"203.0.113.7","key":"Zq3xK9pL2mN8vB4cR7tY1wE5uI0oA6sD"`,
	}
	for name, value := range values {
		for _, field := range []string{name, "never_heard_of"} {
			for kind, v := range map[string]any{
				"text": value, "bytes": []byte(value.(string)),
				"list": []any{value}, "map": map[string]any{field: value}, "text map": map[string]string{field: value.(string)},
			} {
				got := fmt.Sprint(Default().MaskFields(map[string]any{field: v}))
				for _, canary := range canaries {
					if strings.Contains(got, canary) {
						t.Errorf("%s as %s in %s: %q stayed in %s", name, kind, field, canary, got)
					}
				}
			}
		}
	}
	for _, card := range []any{uint(4111111111111111), json.Number("4111111111111111")} {
		if got := Default().MaskValue(card); got != Card {
			t.Errorf("%T: got %v", card, got)
		}
	}
}

func TestSafeCutLeavesNoPartOfAValue(t *testing.T) {
	t.Parallel()
	custom, err := New([]CustomPattern{{Name: "tax-id", Pattern: `\bNIP-\d{10}\b`}, {Name: "customer", Pattern: `CUST-\d+\s`, Replacement: "[customer] "}})
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{
		"jan.kowalski@example.com", "+48 601 234 567", "203.0.113.77", "order #000000123",
		"4111 1111 1111 1111", "Zq3xK9pL2mN8vB4cR7tY1wE5uI0oA6sD", "NIP-1234567890", "00-950 Warszawa", "CUST-123456",
	} {
		before := strings.Repeat("żółw ", 50) + "x: "
		text := before + value + " and more text"
		want := custom.MaskText(text)
		for limit := len(before); limit <= len(before)+len(value); limit++ {
			got := custom.SafeCut(text, limit)
			if len(got) > limit || !utf8.ValidString(got) || !strings.HasPrefix(text, got) {
				t.Fatalf("%s at %d: bad cut %q", value, limit, got)
			}
			if masked := custom.MaskText(got); !strings.HasPrefix(want, masked) {
				t.Errorf("%s at %d: left %q", value, limit-len(before), masked[len(masked)-min(40, len(masked)):])
			}
			const next = "\nmore"
			if masked := strings.TrimSuffix(custom.MaskText(got+next), next); !strings.HasPrefix(want, masked) {
				t.Errorf("%s at %d, more lines after it: left %q", value, limit-len(before), masked[len(masked)-min(40, len(masked)):])
			}
			if len(got) < limit-200 {
				t.Errorf("%s at %d: %d bytes lost", value, limit, limit-len(got))
			}
		}
	}
	if got := custom.SafeCut("short", 10); got != "short" {
		t.Errorf("got %q", got)
	}
}

func TestSafeCutLosesLittleInTextFullOfValues(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"jan@example.com,", "203.0.113.77, ", `{"email":"jan@example.com","ip":"203.0.113.7"},`} {
		text := strings.Repeat(value, 400)
		for limit := len(text) / 2; limit < len(text)/2+2*len(value); limit++ {
			got := Default().SafeCut(text, limit)
			if lost := limit - len(got); lost > 100 {
				t.Errorf("%q cut at %d: %d bytes lost", value, limit, lost)
			}
		}
	}
}

func TestIPv6WithPort(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"[client 2001:db8::7:45614] x":              "[client [ip]:45614] x",
		"[client 2001:db8:1:2:3:4:5:6:45614] x":     "[client [ip]:45614] x",
		"[client 2001:db8:1:2:3:4:5:6:80] x":        "[client [ip]:80] x",
		"2001:db8::7:45614":                         "[ip]:45614",
		"2001:db8::7:45614: refused":                "[ip]:45614: refused",
		"[2001:db8::7]:45614":                       "[[ip]]:45614",
		"took 12:30:45:123456 in a:b:c:d:e:f:12345": "took 12:30:45:123456 in a:b:c:d:e:f:12345",
		"Class::method:45614":                       "Class::method:45614",
	} {
		if got := Default().MaskText(text); got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}

func TestLongTableNamesAreKept(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"catalog_category_product_index_store1",
		"catalog_category_product_index_store1_replica",
		"catalog_product_index_price_bundle_opt_tmp2",
		"catalogrule_product_price_replica_store1024",
		"ps_layered_price_index_shop1_currency1",
		"wp_wc_order_product_lookup_archive2026",
		"sw_product_search_keyword_backup2026",
		"idx_product_visibility_search_index2",
	} {
		text := "Table 'shop." + name + "' doesn't exist"
		if got := Default().MaskText(text); got != text {
			t.Errorf("got %q, want %q", got, text)
		}
	}
}

func TestLongKeysStayMasked(t *testing.T) {
	t.Parallel()
	for _, key := range []string{
		"9f2c4e7a1b8d3f6e0a5c2d9b7e4f1a8c3d6b0e5f",  // hex
		"9f2c4e7a-1b8d-3f6e-0a5c-2d9b7e4f1a8c",      // UUID
		"9f2c4e7a1b8d3f6e0a5c2d9b7e4f1a8c",          // UUID without dashes
		"dGhpcyBpcyBub3QgYSByZWFsIGtleSAxMjM0NQ",    // base64
		"Xk3_pQz9Lm-Tr7vWn2bYc8Hd5_Ja1sFg6Ee4Uo0Ri", // base64url
		"sess_ab12cd34ef56gh78ij90kl12mn34op56",     // session id
		"whsec_q8Rt2Lp9Xc4Vb7Nm1Zk6Hj3Gf5Ds0Aa",     // prefixed key
		"Catalog_Category_Product_Index_Store1",     // capitals
		"CATALOG_CATEGORY_PRODUCT_INDEX_STORE1",     // capitals
		"blz_missing_BLZ-jnt12-0000013_Za",          // capitals and dashes
		"catalog-category-product-index-store1",     // dashes
		"catalog_category_product_index_abc1def",    // digit inside a word
		"catalog_category_product_index_store12345", // five digits
		"catalog_category_product_index_s1",         // one letter
		"catalog_category_product_index_1",          // a word without letters
		"catalog__category_product_index_store1",    // two underscores
		"_catalog_category_product_index_store1",    // underscore in front
		"abcdefghijklmnopqrstuvwx_yz0123456789",     // two words
		"qkzjvhwpxmtrnbgfdlsaqkzjvhwpxmtr1234",      // one word
		"a1b2_c3d4_e5f6_a7b8_c9d0_e1f2_a3b4_c5d6",   // mixture
	} {
		if got := Default().MaskText("value " + key + " here"); strings.Contains(got, key) {
			t.Errorf("%q kept", key)
		}
	}
	// A rule for secrets wins over the exception for names.
	const name = "catalog_category_product_index_store1"
	for text, want := range map[string]string{
		"api_key=" + name:                      "api_key=[secret]",
		"Authorization: Bearer " + name:        "Authorization: [secret] [token]",
		"got sk_live_catalog_category_store12": "got [token]",
	} {
		if got := Default().MaskText(text); got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}

func TestRemoteUser(t *testing.T) {
	t.Parallel()
	for user, want := range map[string]string{"jsmith": Name, "-": "-", "": ""} {
		raw := "203.0.113.7 - " + user + ` [23/Dec/2026:10:00:00 +0100] "GET /jsmith HTTP/1.1" 200 5`
		fields := map[string]any{"remote_user": user}
		text := raw
		MaskRemoteUser(fields, &text)
		if fields["remote_user"] != want || text != strings.Replace(raw, " "+user+" [", " "+want+" [", 1) {
			t.Errorf("%q: %v, %q", user, fields, text)
		}
	}
}

func TestRemoteUserOfAnUnparsedLine(t *testing.T) {
	t.Parallel()
	const when = "[23/Dec/2026:10:00:00 +0100]"
	for line, want := range map[string]string{
		"2001:db8::7 - jsmith " + when:                         "2001:db8::7 - [name] " + when,
		"worker job - retry of import for " + when + " failed": "worker job - retry of import for " + when + " failed",
	} {
		text := line
		MaskRemoteUser(nil, &text)
		if text != want {
			t.Errorf("%q: got %q", line, text)
		}
	}
}

func TestRemoteUserOfAnUnparsedLineOfAnotherShape(t *testing.T) {
	const clf, iso = "23/Dec/2026:10:00:00 +0100", "2026-12-23T10:00:00+01:00"
	for _, line := range []string{
		"Dec 23 10:00:00 web1 nginx: 203.0.113.7 - jsmith [" + clf + `] "GET / HTTP/1.1" 200`,
		"203.0.113.7 ident1 jsmith [" + clf + `] "GET / HTTP/1.1" 200`,
		"203.0.113.7 - jsmith [" + iso + `] "GET / HTTP/1.1" 200`,
		"2001:db8::7 - jsmith [" + iso + `] "GET / HTTP/1.1" 200`,
		"203.0.113.7:4321 - jsmith [" + iso + `] "GET / HTTP/1.1" 200`,
		strings.Repeat(`500 "x" `, 200) + "203.0.113.7 - jsmith [" + iso + `] "GET / HTTP/1.1" 200`,
		"app | web | 203.0.113.7 - jsmith " + clf + ` "GET /index.php" 200`,
	} {
		text := line
		MaskRemoteUser(nil, &text)
		if want := strings.Replace(line, "jsmith", Name, 1); text != want {
			t.Errorf("%q, want %q", text, want)
		}
	}
	for _, line := range []string{
		"Blocked 203.0.113.7 for user [" + iso + "]",
		"connect 10.0.0.5 - retry scheduled [" + iso + "]",
		"job at 10:00:00 took long [" + clf + "]",
		"203.0.113.7 - - [" + iso + `] "GET / HTTP/1.1" 200`,
		"203.0.113.7 ident1 - [" + clf + `] "GET / HTTP/1.1" 200`,
		"203.0.113.7 10.0.0.1 - - [" + clf + `] "GET / HTTP/1.1" 200`,
		"203.0.113.7 - - - [" + clf + `] "GET / HTTP/1.1" 200`,
		"Blocked 203.0.113.7 after five attempts [" + iso + `] "login"`,
		"Client 10.0.0.1 was blocked by rule [" + iso + `] "SQL injection"`,
		"release 1.2.3 is out [" + clf + `] "quoted"`,
	} {
		text := line
		MaskRemoteUser(nil, &text)
		if text != line {
			t.Errorf("ordinary text changed: %q -> %q", line, text)
		}
	}
}

func TestHideSpansFindsTheirPlaceInMaskedText(t *testing.T) {
	custom, err := New([]CustomPattern{{Name: "code", Pattern: `code (\w+)`, Replacement: "code-$1"}, {Name: "shop", Pattern: `shop\d+`, Replacement: "(shop)"},
		{Name: "around", Pattern: `key (\w+)`, Replacement: "a${1}b"}, {Name: "swapped", Pattern: `(\w+) of (\w+)`, Replacement: "$2 of $1"}})
	if err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		m            *Masker
		text, hidden string // hidden is the part of text to hide
		want         string
	}{
		"untouched text":                           {Default(), "pin violet end", "violet", "pin [order] end"},
		"masked already":                           {Default(), "by jan@example.com end", "jan@example.com", "by [email] end"},
		"part masked":                              {Default(), "by violet jan@example.com amber end", "violet jan@example.com amber", "by [email] end"},
		"more masked":                              {Default(), `password="violet amber" end`, `"violet`, "password=[secret] end"},
		"the same word elsewhere":                  {Default(), "violet by violet", "violet", "[order] by violet"},
		"either of two places":                     {Default(), "to 192.0.2.1 violet 192.0.2.2 192.0.2.3 violet 192.0.2.4 violet", "192.0.2.1 violet", "to [ip] [ip] [ip] violet [ip] violet"},
		"beside a custom one":                      {custom, "shop12 pin violet", "violet", "(shop) pin [order]"},
		"text a custom pattern kept":               {custom, "code violet, amber", "violet", "code-[order], amber"},
		"text a custom pattern joined":             {custom, "key violet, amber", "violet", "a[order]b, amber"},
		"text a custom pattern moved":              {custom, "violet of amber, pw!@#", "pw!@#", "[order]"},
		"text a custom pattern may have put there": {custom, "key aaa", "aaa", "[order]"},
		"text without its NUL bytes":               {Default(), "a\x00b viol\x00et end", "viol\x00et", "ab [order] end"},
		"text cut again":                           {Default(), "pin violet end [cut by blazelog: 5 bytes left out]", "violet", "pin [order] end [cut by blazelog: 5 bytes left out]"},
		"nothing to hide":                          {Default(), "violet", "", "violet"},
	} {
		at := strings.Index(test.text, test.hidden)
		spans := []Span{{at, at + len(test.hidden), Order}}
		if test.hidden == "" {
			spans = nil
		}
		if got := test.m.HideSpans(test.text, test.m.MaskText(test.text), spans); got != test.want {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
}
