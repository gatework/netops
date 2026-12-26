// Package archive is the configuration version repository: every backup of
// every device, deduplicated by content.
//
// Layout:
//
//	<root>/objects/<aa>/<sha256>          configuration text, stored once
//	<root>/devices/<name>/index.json      the device's versions, oldest first
//
// Put records a version for each backup. When the normalized digest equals
// the latest version's, nothing new is stored and the result says the
// configuration is unchanged; otherwise the text is stored under its raw
// digest. Versions, Latest and At answer "what changed and when"; Get
// returns the text for diffing or restore. Prune applies a retention
// policy and removes unreferenced objects. Publications use a shared archive
// lock after locking one device. Prune holds the exclusive archive lock for
// validation, retention and object collection. All indices and referenced
// objects must pass integrity checks before retention begins.
//
// ObserveSession and Import preserve the exact text they receive.
// ObserveSession commits a verified configuration and its acquisition receipt
// in the same index, including when closing the session failed. A failed read
// updates only the attempt. If persistence fails, the caller still receives
// the current attempt and any verified configuration. Offline reads and fresh
// auto hits leave the index untouched.
package archive
