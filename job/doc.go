// Package job runs scheduled operations: nightly backups, periodic
// collection, compliance sweeps.
//
// A Spec is "@every 5m", "@hourly", "@daily", "@midnight", "@weekly",
// "@monthly" or a numeric five-field cron expression ("minute hour
// day-of-month month day-of-week"). Sunday is 0, Saturday 6. The caller
// supplies the time zone, default UTC. Inline zones, names, seconds and
// other descriptors are rejected. @every requires at least one minute,
// while Every accepts sampling intervals down to one second.
//
// A Scheduler runs each job on its own timeline: a
// run never overlaps the previous run of the same job, and times missed
// while a run was still going (or the process was down) are not caught
// up, so a restart does not unleash a burst of runs. Every run is
// recorded through the History port, and failures can be published as
// events. A panic in a job is an internal failure. History, event publisher
// and observer panics are isolated from the result. Callbacks must return
// normally or panic, and must not use runtime.Goexit.
package job
