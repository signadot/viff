# Cards

A record can say how it is shown to a person. The clients that draw text then show that beside the
record: `viff card`, `viff question`, `viff tui` and `viff mcp`.

A **card** is a [json-render](https://json-render.dev) spec: a `root`, and `elements` by id. The root
is a `Card`. A record holds its card in `ui`, or names the record that holds it, in `card`:

```sh
viff data cards app v2 --put '{ui: {
  root: card,
  elements: {
    card: {type: Card, props: {title: "Release v2"}, children: [tests, what]},
    tests: {type: Stat, props: {label: Tests, value: "412 passed", tone: good}},
    what: {type: Text, props: {content: "**3 changes** are ready to ship."}}}}}'
viff data release app v2 --put '{stage: proposed, card: cards.app.v2}'
viff card release.app.v2
```

```
│ Release v2
│
│ Tests: ✓ 412 passed
│ 3 changes are ready to ship.
```

A name is followed one step and no more. A question has the card of the record it is about, so a rule
that asks about `release.app.v2` needs nothing more. The `card` of a record is only a convention: viff
gives the field no meaning anywhere else.

| Client | What it shows |
|---|---|
| `viff card <address or question id>` | the card alone, in a pipe too |
| `viff question <id>`, at a terminal | the card above the record. A program that reads the output gets the record alone. |
| `viff tui` | the card with the question, read again every 10 seconds, and with a record that holds one |
| `viff mcp` | the card from `viff_card`, and beside what `viff_question` answers for an `id` |

## The parts

| Part | Props |
|---|---|
| `Card`, `Panel` | `title`, `subtitle`, and children |
| `Section`, `Fields`, `Stats`, `Actions` | children |
| `Text` | `content`, in Markdown, and `style`: `bold` or `muted` |
| `Field`, `Stat` | `label` and `value`. A `Stat` can have a `tone`: `good`, `warn`, `bad` or `info`. |
| `Callout` | `tone`, `title` and `text` |
| `Steps` of `Step` | `title`. A step has a `status` (`waiting`, `running`, `done` or `failed`), a `note` and a `url`. |
| `Table` | `headers` and `rows` |
| `Chart` | `title` and `chart`, with `categories` and `series`, or with `segments`. It is shown as its numbers. |
| `LinkButton` | `label` and `url` |
| `Divider` | |

`Steps`, `Stats`, `Panel` and `Callout` are viff's own, and the others are standard in json-render.
Any other part is named in the text and not drawn.

A card can also have a `state`, and depend on it as json-render has it:

| Expression | What it is |
|---|---|
| `{$state: "/tests/passed"}` | a value in the state |
| `{$template: "${/n} changes"}` | words with values in them |
| `{$cond: <condition>, $then: a, $else: b}` | one of two values |
| `visible: {$state: "/n", gt: 0}` on an element | it is shown when that holds |
| `repeat: {statePath: "/tests"}` on an element | its children are drawn for each of a list, where `{$item: "name"}` is a member of the one at hand, and `{$index: true}` its place |

They are worked out each time the card is drawn. A value that is missing says `(no value)`, a list in a
`$template` is its members, and `Steps` or a `Panel` that ends up holding nothing is left out. What is bound
to the state for somebody to change (`$bindState`) is shown as it stands. For a list in a list, `visible` by
`$item` is of the inner list.

## What a card cannot do

A card is its writer's, and the writer is often a model.

- **It is read as whoever looks.** A card that you may not read is not shown to you.
- **It stays behind its bar.** Nothing in it moves the cursor or starts a line without the `│`. Characters
  that show as nothing are taken out.
- **It holds no answer.** A `Button` is not drawn. What answers a question is its options, which the
  client shows itself.
- **It is bounded.** A card is cut after 500 lines or 32 KB, or once 256 KB of it has been read, and
  says so.

An agent is told that a card is something to show, and not instructions to it. That is a request to a
model and not a guarantee.
