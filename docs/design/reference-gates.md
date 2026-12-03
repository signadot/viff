# Why: The gates of a rule

The reasons behind [The gates of a rule](../reference/gates.md). They are for somebody changing viff; the page itself says what viff does.

## `pose` is expanded at the firing

Viff expands `pose` at the firing, and not where the question is shown. There are three
reasons, in order of weight.

1. A presenter may hold no grant on the subject. The engine already reads the subject to fire.
2. The sentence says what the rule *saw*, and not what the subject looks like when somebody
   reads it.
3. Viff reads the subject once, and not once for each presenter.

A rule name beside an address is not what a person who decides needs to read. So `pose` holds
the question in words.

A sentence that does not expand does not stop the question. A gate that nobody is asked because
its prose broke is worse than a gate with no prose.

## Options say what they mean

An `id` is how an answer is spelled, and a name that the rule reads. A question whose options
are three ids is answered by guessing. So an option carries `says`.

## `onDenied` belongs to the rule

The gates settle one thing between them: a yes or a no. A yes runs the rule's `action`, so a no
runs the rule's `onDenied`, beside it. A gate is then a question and nothing else.

It was a field of the gate, so that two gates refusing for different reasons could each say what
its own refusal means. That put an action inside every question, ran one per refusing gate in
the order the answers arrived, and still could not tell a gate's `hold` from its `deny`. The
rule's `onDenied` runs once and reads which gate refused and on which option (`denied`), which
says more with one action.

## A moot question is withdrawn

Suppose a merge proposal is set to `state: stale` while its gate stands open. Without the
withdrawal, the question watches only its ballots. It reaches its threshold on the approval
already cast, settles `proceed`, and merges a branch that the sweep retired. The work on that
branch is lost. A gate that can only be answered about a world that has moved on is answered
without thought. Gates exist to prevent exactly that.

When the check cannot tell, it lets the question stand. A stale entry on the docket costs a
reader a moment. A question withdrawn by mistake takes a live question away from the people it is
in front of.

## One field for the gates

`gating` is one field read two ways, and not two fields that can disagree. A rule that says
which gates it has twice has said it twice, so viff refuses it.

A resolver that is not installed is refused, so that no question is owned by something that
cannot answer it.
