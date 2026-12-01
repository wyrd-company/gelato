// Package config loads Gelato's server configuration.
//
// # Sources and precedence
//
// Gelato reads each setting from these sources, from lowest to highest
// precedence. A value from a later source replaces the value from an earlier
// one:
//
//  1. Built-in defaults.
//  2. The configuration file, in YAML. Gelato reads the file that
//     `GELATO_CONFIG_LOCATION` names when a file exists there, and otherwise
//     `config.yaml` in the data path. When neither file exists, `gelato serve`
//     writes the built-in defaults to `config.yaml` in the data path.
//  3. `SOFT_SERVE_` environment variables, which Gelato reads for
//     compatibility with Soft Serve.
//  4. `GELATO_` environment variables.
//
// The keys in `initial_admin_keys` are the exception: keys from an
// environment variable are added to the keys from the file.
//
// Gelato ignores keys in the file that it does not know. It checks the
// result when it starts and refuses to start when a setting is invalid.
//
// The data path holds the repositories, the database and the default
// configuration file. It comes from `GELATO_DATA_PATH`, and relative paths
// in `ssh.key_path`, `ssh.client_key_path`, `http.tls_key_path`,
// `http.tls_cert_path` and an SQLite `db.data_source` are resolved against it.
package config
