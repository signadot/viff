# Scopes on the platform

This page is how a scope works inside viff: docd and logd. What a user
types and sees is in [scopes.md](../reference/scopes.md).

## Dropping a scope

`POST /scope/delete?scope=<name>` removes the overlay in one step, through the `DeleteScope` of
logd.

The store provides scopes, and the surface of viff does not. logd and docd make the
copy-on-write overlay, and the route asks the store to drop one. A store without real scopes
answers 501.

## The program of a scope

**No charter runs in a scope.** The queue of charter requests and the reconciler of firings
are one each, for the root store. Neither reads a scope. A charter route or a flow route that
names a scope is refused, and changes nothing.

A scope owns the tasks that `task run -scope` started in it, and the gates that those tasks
raised. Their records stand in the scope's overlay. They share one task runtime and one gate
registry with baseline. Everything else that the scope can see belongs to baseline, and the
scope reads it through the overlay.

## Grants in a scope

A grant is live too, because the check reads a mirror of the records and not the store. But a
grant has no live half that runs anywhere. The mirror is a cache of records, and it layers as
records do.
