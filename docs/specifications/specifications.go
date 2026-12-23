// Package specifications embeds the definitions in this folder that Gelato
// reads at run time.
package specifications

import _ "embed"

// ConfigurationSchema is the JSON Schema of Gelato's configuration, which
// configuration.yml introduces.
//
//go:embed configuration.schema.v1.json
var ConfigurationSchema []byte
