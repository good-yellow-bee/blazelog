package agent

import (
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

// maskingSamples are made-up entries of each log format.
var maskingSamples = []struct{ name, typ, text string }{
	{"nginx_access", "nginx", `203.0.113.17 - - [22/Dec/2026:10:00:00 +0000] "GET /catalog/product/view/id/4821/MKperf-0000017E HTTP/1.1" 200 12345 "https://shop.example/kategoria/buty-" "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"`},
	{"nginx_access_mobile", "nginx", `203.0.113.18 - - [22/Dec/2026:10:00:00 +0000] "GET /checkout/cart/add/product/482/MKperf-0000018E HTTP/1.1" 200 45678 "https://shop.example/rest/V1/products/" "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1"`},
	{"nginx_error", "nginx", `2026/12/22 10:00:00 [error] 1234#0: *5678 open() "/var/www/html/pub/media/a.jpg" failed (2: No such file or directory), client: 203.0.113.7, server: shop.example, request: "GET /media/a.jpg HTTP/1.1", host: "shop.example"`},
	{"apache_access", "apache", `198.51.100.4 - jan [22/Dec/2026:10:00:00 +0100] "POST /index.php?controller=order&step=2 HTTP/1.1" 302 512 "https://shop.example/cart" "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0"`},
	{"apache_error", "apache", `[Tue Dec 22 10:00:00.123456 2026] [php:error] [pid 1234:tid 139] [client 203.0.113.7:51234] PHP Fatal error:  Uncaught Error: Call to a member function getId() on null in /var/www/html/src/Cart.php:42, referer: https://shop.example/cart`},
	{"magento", "magento", `[2026-12-22T10:00:00.123456+00:00] main.CRITICAL: Invalid value of "abc" provided for the sku field {"exception":"[object] (Magento\\Framework\\Exception\\LocalizedException(code: 0): Product not found at /var/www/html/vendor/magento/module-catalog/Model/ProductRepository.php:123)","order_id":"000000123","customer_email":"jan.kowalski@example.com"} []`},
	{"prestashop", "prestashop", "*ERROR* \tv8.2.9\t2026/12/22 - 20:50:04: Cart 4821 of customer Jan Kowalski has no address at line 42 in file src/Adapter/Cart.php"},
	{"wordpress", "wordpress", `[22-Dec-2026 10:00:00 UTC] PHP Warning:  Undefined array key "billing_phone" in /var/www/html/wp-content/plugins/shop/checkout.php on line 87`},
	{"woocommerce", "woocommerce", `2026-12-22T10:00:00+00:00 CRITICAL Uncaught Error: Order 1234 not paid for Jan Kowalski <jan@example.com> in /var/www/html/wp-content/plugins/woocommerce/includes/class-wc-order.php:55 CONTEXT: {"order_id":1234,"source":"fatal-errors"}`},
	{"shopware", "shopware", `[2026-12-22T10:00:00.405560+00:00] request.CRITICAL: Uncaught PHP Exception Shopware\Core\Framework\ShopwareHttpException: "Cart not found" at /var/www/html/src/Core/Checkout/Cart.php line 57 {"exception":"[object] (Shopware\\Core\\Checkout\\Cart\\CartException(code: 0): Cart not found at /var/www/html/src/Core/Checkout/Cart.php:57)","request":{"uri":"/store-api/checkout/cart","method":"GET"}} []`},
	{"php_trace", "php", "[22-Dec-2026 10:00:00 UTC] PHP Fatal error:  Uncaught PDOException: SQLSTATE[HY000] [2002] Connection refused in /var/www/html/db.php:12\nStack trace:\n#0 /var/www/html/db.php(12): PDO->__construct('mysql:host=db', 'shop', 'x')\n#1 /var/www/html/index.php(8): Db::connect()\n#2 {main}\n  thrown in /var/www/html/db.php on line 12"},
}

func BenchmarkMaskEntry(b *testing.B) {
	for _, s := range maskingSamples {
		b.Run(s.name, func(b *testing.B) {
			p, ok := parser.New(s.typ, nil)
			if !ok {
				b.Fatalf("unknown type %s", s.typ)
			}
			j := newJoiner(p, nil)
			masker := privacy.Default()
			plain := j.entry(&openEntry{lines: []string{s.text}}).entry
			b.SetBytes(int64(len(s.text)))
			b.ReportAllocs()
			for b.Loop() {
				maskEntry(masker, cloneEntry(plain), 0)
			}
		})
	}
}

// cloneEntry copies the entry and its fields, which maskEntry writes into; labels are only replaced.
func cloneEntry(e *models.LogEntry) *models.LogEntry {
	c := *e
	c.Fields = make(map[string]any, len(e.Fields))
	for k, v := range e.Fields {
		c.Fields[k] = v
	}
	return &c
}
