// Package bootstrap gathers what a command-line tool needs before it can
// work: its configuration file, credentials environment, paths, logger and
// a file-descriptor budget for parallel sessions.
//
// Every gatework tool shares one layout. Configuration is discovered as
// $<APP>_CONFIG, then ./<app>.yml, then <ConfigDir>/<app>.yml. ConfigDir
// defaults to ~/.gatework and DataRoot to ~/.local/share/gatework/v1. Override
// the roots with GATEWORK_CONFIG_HOME and GATEWORK_DATA_HOME. The v1 suffix
// also applies to custom private data roots. Under DataRoot,
// environments/<name> holds cache, immutable snapshots and tools/<app>.
// YAML is decoded strictly, so a misspelled key is an error. Credentials
// come from the process environment overlaid on a .env file next to the
// configuration, which must be private (mode 0600); with the default
// layout that is ~/.gatework/.env, shared by every tool.
package bootstrap
