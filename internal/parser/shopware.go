package parser

import (
	"github.com/good-yellow-bee/blazelog/internal/models"
)

// NewShopwareParser creates a parser for Shopware 6 logs (var/log/prod-<date>.log, dev.log).
func NewShopwareParser(opts *Options) Parser {
	return &monologParser{
		BaseParser: NewBaseParser(opts),
		name:       "shopware",
		logType:    models.LogTypeShopware,
		whole:      true,
	}
}
