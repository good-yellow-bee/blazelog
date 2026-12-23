package parser

import (
	"strings"
	_ "time/tzdata" // zone names must work where the system has no time zone files
)

// builtin lists the built-in parsers in the order auto-detection tries them. Formats that
// look the same are told apart only by the type the user names.
var builtin = []func(*Options) Parser{
	func(o *Options) Parser { return NewMagentoParser(o) },
	func(o *Options) Parser { return NewPrestaShopParser(o) },
	NewShopwareParser,
	func(o *Options) Parser { return NewWordPressParser(o) },
	NewPHPParser,
	NewWooCommerceParser,
	NewNginxParser,
	func(o *Options) Parser { return NewNginxAccessParser(o) },
	func(o *Options) Parser { return NewNginxErrorParser(o) },
	NewApacheParser,
	func(o *Options) Parser { return NewApacheAccessParser(o) },
	func(o *Options) Parser { return NewApacheErrorParser(o) },
}

// init registers all built-in parsers with the default registry.
func init() {
	for _, newParser := range builtin {
		Register(newParser(nil))
	}
}

// New returns a parser for the type name used in settings and commands: built-in, custom
// or "auto", which looks at each entry.
func New(name string, opts *Options) (Parser, bool) {
	if name == "auto" {
		return newAutoParser(opts), true
	}
	if p, ok := DefaultRegistry.customParsers[name]; ok {
		if custom, isCustom := p.(*CustomParser); isCustom {
			return custom.withOptions(opts), true
		}
		return p, true
	}
	for _, newParser := range builtin {
		if p := newParser(opts); p.Name() == name {
			return p, true
		}
	}
	return nil, false
}

// Names lists the types of the built-in parsers.
func Names() string {
	names := make([]string, 0, len(builtin))
	for _, newParser := range builtin {
		names = append(names, newParser(nil).Name())
	}
	return strings.Join(names, ", ")
}
