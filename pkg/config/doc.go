// Package config loads Gelato's server configuration.
//
// The JSON Schema in docs/specifications is the contract: it holds the keys,
// types, defaults and descriptions, and the names of the environment
// variables and flags follow from the keys. [Load] reads each source into a
// layer of settings, checks each layer against the schema, and combines them
// into a [Config].
package config
