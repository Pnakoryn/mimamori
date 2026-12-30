# An outside agent matches unidentified releases

A release name no rule recognises can be obvious to a language model (a translated title, an
abbreviation). mimamori does not call a model itself: an MCP client does, with the model its owner
chooses. mimamori gives it the names (`list_unidentified`), a way to save the answer (`fix_match`) and
the procedure (the prompt `match_releases`). A saved title is an ordinary alias, so the rules
recognise later releases without the agent, and the ranking rules still choose between releases.

The list comes from the stored releases, not from the decisions log. The planner decides only about
releases of a series it looks for, so a release without a series never has a decision; the page
`/diagnostics/unidentified`, which read the log, stayed empty. Each release is identified again when
the list is read, so one that an alias, a pin or a new show settles leaves the list at once.

A built-in model connection was rejected: it adds an endpoint, a key, a prompt and failure modes to a
service whose choices are meant to be predictable and explainable.
