// Package bootstrap resolves application settings, inventory references,
// credentials, diagnostic logging and resource budgets.
//
// Native tools call ProcessOptions.Start once. The managed root defaults to
// ~/.gatework, or GATEWORK_HOME when explicitly set. The root gatework.yml
// selects layout version 3. A named environment owns its config, secrets,
// durable data, cache, artifacts, logs and run directories. Layout and
// EnvironmentPaths expose the same vocabulary without opening any stores.
//
// Linked services inject Env per request. They must never call ProcessOptions.Start or
// change the process environment between invocations. Standalone SDK clients
// without a GATEWORK_HOME keep their explicitly unversioned API behavior.
package bootstrap
