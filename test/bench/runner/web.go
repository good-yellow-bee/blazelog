//go:build bench

package main

import (
	"fmt"
	"net/http"
	"os"
	"regexp"
	"time"
)

// webCases read the logs of real programs; compose.yml starts them for the full part.
var webCases = []testCase{
	{"web-nginx-access", true, web("nginx", "nginx-access.log", nil, "http://nginx/err.php")},
	{"web-nginx-access-main", true, web("nginx", "nginx-access-main.log", nil, "http://nginx/err.php")},
	{"web-nginx-error", true, web("nginx-error", "nginx-error.log", nginxStart, "http://nginx/err.php")},
	{"web-nginx-error-no-php", true, web("nginx-error", "nginx-error.log", nginxStart, "http://nginx/down/err.php")},
	{"web-php-file", true, web("wordpress", "php.log", bracket, "http://nginx/file/err.php")},
	{"web-apache-access", true, web("apache", "access.log", nil, "http://apache/err.php")},
	{"web-apache-error", true, web("apache-error", "error.log", bracket, "http://apache/err.php")},
}

// web causes 200 errors by real requests and reads the log the program wrote.
func web(typ, file string, start *regexp.Regexp, url string) func(*env) {
	return func(e *env) {
		get := func(kind, id string) {
			resp, err := http.Get(fmt.Sprintf("%s?c=%s&id=%s", url, kind, id))
			check(err)
			resp.Body.Close()
		}
		e.logs = "/weblogs"
		e.logFile = file
		e.start = start
		e.background = true // the log is shared by several cases
		e.tolerance = 3 * time.Second
		e.waitFor("the program to write its log", 30*time.Second, func() bool {
			resp, err := http.Get(url + "?c=fatal") // some logs appear with the first error
			if err != nil {
				return false
			}
			resp.Body.Close()
			_, err = os.Stat(e.path(file))
			return err == nil
		})
		e.source(typ, e.path(file))
		e.up()
		kinds := []string{"fatal", "lines", "warning", "log"}
		for i := range 200 {
			get(kinds[i%len(kinds)], e.cause(time.Now()))
		}
	}
}
