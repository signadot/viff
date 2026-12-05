# Why: The action of a rule

The reasons behind [The action of a rule](../reference/action.md). They are for somebody changing viff; the page itself says what viff does.

## An install acts on the world

An install evaluates the rules against what is already there, so that an install acts on the
world and not only on what happens next. This is why a derive must write only the fields it owns.

## `at:` and `path:` in a read

The address is `at:` in a read and `path:` in a condition. This looks inconsistent, and is not.
In a read, `path:` is already the field path inside the payload, and two things cannot both be
`path`.

A store is one document. So an address is a path to a node in it, and `path:` continues it into
the payload. `!get-path` and `!list-paths` follow the split of go-tony, where `GetKPath` returns
one node and rejects a wildcard, and `ListKPath` collects.

## Why the tag is the whole spelling

A magic key would turn a payload somebody wrote into a lookup that nobody asked for. So only the
tag makes a path read, and a plain key stays data.

## The answer contract

A charter that patches `.[data.class]` onto its subject depends on the task producing a `class`.
Without a contract, viff checks that dependency at patch time. The work is done then, and the
tokens are spent. What is left is a hook error on the task entity, and a subject stuck at a stage
that no rule matches.

A prompt that asks for a shape does not prevent this. An agent that has just read nine files
narrates, and puts its answer in a fence. A prompt is advice that a model may ignore. `answer`
is the same request, made enforceable.

## One kind of expression

The strings of a spawn and the values of a `patch` and a `derive` are tony expressions, evaluated
by one evaluator against the same names. An author learns one grammar. What a firing reads, and
what a derive's install check allows, are asked of the expressions themselves, so what is decided
and what is evaluated cannot drift apart.

The whole-value form is what keeps a charter's meaning fixed. `.[result]` writes the object a
task returned, as an object. `"saw $[result]"` asks for text, and a document renders as tony on
one line, its fields in name order, in a patch as in a prompt. So the only question text raises
is *which* text, and leaves that do not change matter more than the feature.

## The hooks are named fields

The three hooks are named fields, and not an `on map[status]*Action`. So an unknown status cannot
be written, and nothing needs validating. The cost is that a fourth terminal status is a change of
schema, and a misspelled `onDoen` is dropped like any other unknown field.

Orphaned is not a status and has no hook. A task that viff and its runner lost is `failed` with
`orphaned: true` on its record, so one hook covers every failure and reads which kind it was.

## A sequence, and no `par`

Nested `onDone`s express a chain. But they drift to the right and, more importantly, have no
arity. The engine knows that a next hook exists, and never how many remain. So a sequence written
that way cannot say where it is. `seq` states the depth.

Breadth is what independent rules that match the same condition already do. A task id carries
both directions. `review@demo.pr.1@…` and `hold@demo.pr.1@…` are two roots about one subject.
`review.onDone@demo.pr.1@…` extends one chain. Breadth *inside* a chain would lose that reading.

`seq` and `spawn` exclude each other on one action. Otherwise "does the sequence wait for the
spawn?" would have no answer.

A chain holds at most one `seq`. So "the sequence this task belongs to" is one ancestor, and not a
stack. So where a firing is in its rule is one position, and not a search.

## Ids drop the brackets

Brackets break on a shell. `zsh` rejects `review.seq[2]@demo.pr.1@12.4480` with `no matches found` before
viff sees it, and people paste ids onto command lines all the time. The join is `@` and not `-`,
because rule names use `-` too, and a `-` join could not be decoded back.

## One reserved name

What the engine writes on a subject uses one reserved name, not a family. Flat keys for each
rule, like `review.made`, would reserve an open set of names out of a payload that is the
author's own document. A single `@sys` root reserves one name, and documents it once, as `flow` is one
reserved key on task entities. Nested predicates keep it readable.

The two halves under it are separate because they grow differently. `charter` gains a key for
each rule. `meta` gains a field for each concern of the lifecycle. Flat, they would collide: a
rule *named* `vanishing` would write its marks exactly where the marker of the lifecycle goes.

The name is `@sys`. The sigil says "reserved" at a glance and leaves every plain word to authors,
and the name does not carry the product's, so renaming the product touches no stored payload.
`@sys` parses unquoted as a key, addresses through kpath, round-trips through the yaml renderer,
and is a plain word to a shell. `~sys` is not, since a shell reads it as a user's home directory.
A leading dot is the other one to avoid: kpath reads `.x.meta.vanishing` back as
`x.meta.vanishing`, and drops the dot without a word instead of refusing it.

## A firing's position is not on its subject

Where a firing is, a sequence's position included, is on the firing obligation record, which
is the system's. The subject is the author's document, and anybody who may write it could
change a position written there. On the subject the engine keeps only the mark that a
position's writes were made, because that mark must land in the same write as the patch it
marks. [How rules run](../platform/engine.md) has the whole design.

## Nobody types a firing

A task's id ends in its firing, so that two firings down in the same hook have two tasks.
The firing is two numbers no person knows. So a command takes the id without it, and the
server finds the task: the live one, or the latest firing's where none is live. Where several
are live it refuses and lists them, because picking one would act on a run the person did not
mean.
