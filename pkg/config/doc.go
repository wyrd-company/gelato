// Package config loads Gelato's server configuration.
//
// # Sources and precedence
//
// Gelato reads each setting from these sources, from lowest to highest
// precedence. A value from a later source replaces the value from an earlier
// one, unless an error stops loading first, as the Errors section describes:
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
// Gelato ignores keys in the file that it does not know.
//
// The data path holds the repositories, the database and the default
// configuration file. It comes from `GELATO_DATA_PATH`, and relative paths
// in `ssh.key_path`, `ssh.client_key_path`, `http.tls_key_path`,
// `http.tls_cert_path` and an SQLite `db.data_source` are resolved against it.
//
// # Errors
//
// Every `gelato` command loads the configuration before it runs, even with
// `--help`, and stops with an error at the first problem. Gelato loads it in
// these steps, so a later step cannot repair an error that stops an earlier
// one:
//
//  1. Gelato finds the configuration file. It reads `GELATO_DATA_PATH` and
//     `GELATO_CONFIG_LOCATION`, or their `SOFT_SERVE_` names, before it reads
//     the file or the variables for the settings. Neither value is
//     validated: a location that names no file falls back to `config.yaml`
//     in the data path.
//  2. Gelato checks the defaults and the file together. A file that sets an
//     invalid combination, such as `openbao.enabled: true` with an `http`
//     `openbao.public_key_url`, stops Gelato even when
//     `GELATO_OPENBAO_PUBLIC_KEY_URL` holds an `https` URL.
//  3. Gelato reads the `SOFT_SERVE_` variables for the settings, then the
//     `GELATO_` variables. A `SOFT_SERVE_` value that is not of its setting's
//     type, such as `SOFT_SERVE_NATS_ENABLED=yes-please`, stops Gelato even
//     when the `GELATO_` variable for the same setting is valid.
//  4. Gelato checks the combined settings again. A `GELATO_` variable can
//     therefore correct a combination that `SOFT_SERVE_` variables made
//     invalid.
package config
