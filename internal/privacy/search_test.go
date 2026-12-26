package privacy

import (
	"reflect"
	"regexp/syntax"
	"slices"
	"strings"
	"testing"
)

// checkSearches compares every search with the expression it stands for.
func checkSearches(t *testing.T, text string) {
	t.Helper()
	same := func(name string, got, want any) {
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s of %q = %v, the expression finds %v", name, text, got, want)
		}
	}
	for name, k := range map[string]*keyed{
		"secret fields": &secretFields, "late secrets": &lateSecrets, "print_r secrets": &printRSecrets,
		"personal fields": &personalFields, "print_r personal fields": &printRPersonal,
	} {
		// The rules search again from where their last match ended, at any byte.
		for from := range len(text) {
			same(name, k.find(text, from, foldsBeyondASCII(text)), shift(k.full.FindStringSubmatchIndex(text[from:]), from))
		}
	}
	for name, s := range map[string]*startsAt{
		"phones after a label": &labelledPhones, "national phones": &nationalPhones, "order words": &orderWords,
		"English streets": &englishStreets, "UK postcodes": &ukPostcodes, "URL queries": &urlQueries,
	} {
		same(name, s.findAll(text), s.full.FindAllStringSubmatchIndex(text, -1))
	}
	same("IPv6", findIPv6(text), reIPv6.FindAllStringIndex(text, -1))
}

// A name added to a pattern and not to the words of its search would be let through.
func TestEveryNameBeginsWithASearchWord(t *testing.T) {
	for pattern, w := range map[string]*words{secretNamesPattern: secretWords, anyPersonalPattern: personalWords} {
		tree, err := syntax.Parse(pattern, syntax.Perl)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range firstLetters(tree) {
			if w.index(name, 0) != 0 {
				t.Errorf("no search word begins %q of %s", name, pattern)
			}
		}
	}
}

// firstLetters are the literal beginnings of everything the expression can match.
func firstLetters(re *syntax.Regexp) []string {
	switch re.Op { //nolint:exhaustive // nothing else has a literal beginning
	case syntax.OpLiteral:
		return []string{strings.ToLower(string(re.Rune))}
	case syntax.OpCapture:
		return firstLetters(re.Sub[0])
	case syntax.OpAlternate:
		var all []string
		for _, sub := range re.Sub {
			all = append(all, firstLetters(sub)...)
		}
		return all
	case syntax.OpConcat:
		// Join what stands before the first part that may be missing or is not a literal.
		begin := []string{""}
		for _, sub := range re.Sub {
			if sub.Op != syntax.OpLiteral && sub.Op != syntax.OpAlternate && sub.Op != syntax.OpCapture && sub.Op != syntax.OpConcat {
				break
			}
			var longer []string
			for _, a := range begin {
				for _, b := range firstLetters(sub) {
					longer = append(longer, a+b)
				}
			}
			begin = longer
		}
		return begin
	}
	return []string{""}
}

// searchSeeds are texts near the edges of what the searches look for.
var searchSeeds = []string{
	`{\"api_key\":\"x\"} login[password]=y my-token : z`,
	"[billing_street] => a\n [auth:protected] => b",
	"pa\u017F\u017Fword=1 to\u212Aen: 2 \u017Ftreet=3 order \u212A",
	"komórka: 601 234 567 KOMÓRKA 601234567 xtel 1234567 tel.nr 123 45 67",
	"(555) 123-4567 0201 1234 5678 +48 601 234 567 12 345 67 89 200 12345",
	"zamówienie nr 5 Order #12 increment_id=7 reorder 1234",
	"221B Baker Street, 15E148 Safari, x9 Main Road, SW1A 1AA M1 1AE",
	"?a=1&b=[query]&c= ?&=2",
	"::1 2001:db8::7334:443 Db::x a:b:c:d:e:f:0:1:2",
}

func TestSearchesFindWhatTheirExpressionsFind(t *testing.T) {
	for _, text := range slices.Concat(searchSeeds, realistic, fragments) {
		checkSearches(t, text)
	}
	for n := range 50 {
		checkSearches(t, generated(n))
	}
}

func FuzzSearches(f *testing.F) {
	for _, s := range searchSeeds {
		f.Add(s)
	}
	for n := range 100 {
		f.Add(generated(n))
	}
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 4096 {
			return // every start of every search is tried
		}
		checkSearches(t, text)
	})
}
