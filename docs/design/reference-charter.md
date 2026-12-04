# Why: The charter

The reasons behind [The charter](../reference/charter.md). They are for somebody changing viff; the page itself says what viff does.

## Confinement belongs to the engine

Isolation by convention holds until somebody edits a rule.

The isolation of a package holds after that edit too. The confinement is a property of the
engine, and not of the rules that stand at one moment. The engine checks every write a rule
makes, when it makes it, against the address of the rule's charter.

## A charter changes by requests in a queue

A charter changes while its rules have work in progress, and two people change charters at
once. Each of those is an interleaving, and each interleaving was a case to handle. Three rules
make them harmless:

- a rule that is installed never changes, and an edit makes a new revision beside it;
- work in progress finishes under the revision it started under;
- requests are taken one at a time, in the order they arrived, each checked against the charter
  as the ones before it left it.

So a firing never sees its rule change, no two requests overlap, and a request is applied whole
or not at all. `internal/trigger/RULE-REVISIONS.md`, in the repository, has the whole design.

## No rule is installed and left waiting

A rule that names a stratum that is not installed is refused. Requests are whole and ordered,
so there is no order of arrival to be tolerant of: the stratum is in the same request, or it
stands already.

## A rule is stored under `!raw`

A write to the store is a tony *patch*. This property makes the store good at everything else.
It also means that the store *executes* the operator tags in a payload, and does not store
them.

A charter is full of operator tags: `value: {branch: !glob "hotfix-*"}`,
`patch: {tmp: !delete null}`.

A rule stored as bare structure does not read back wrong. It cannot be read back at all. The
write leaves an entity whose own patch log does not apply
(`glob patching "null" gave cannot patch with glob operation`).
