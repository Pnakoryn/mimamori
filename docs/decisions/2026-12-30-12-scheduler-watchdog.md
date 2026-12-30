# A stuck scheduler ends the process

Jobs get no time limit of their own. A job that hangs may ignore its context, so cancelling it
would not free the scheduler; only a new process does. `serve` therefore watches the scheduler's
progress, shuts down on a stall and forces exit 1 after 30 seconds, and the supervisor restarts it.
`/healthz` answers 503 for the same condition, for probes; Docker alone would not act on that.

The limits (2 hours per job, 5 minutes between passes) are constants, not settings.

`mimamori healthcheck` reads `listen` from the file and the environment only, as `serve` does:
it is a bootstrap key, and the database is not opened.
