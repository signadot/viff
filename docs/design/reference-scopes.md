# Why: Scopes

The reasons behind [Scopes](../reference/scopes.md). They are for somebody changing viff; the page itself says what viff does.

## No charter runs in a scope

One queue takes the requests that change a charter, and one reconciler carries the firings,
both for the root store. What a scope would be to either is not designed. So a charter command
about a scope is refused, and changes nothing. A refusal is better than a charter that
installs and never runs.

Running the rules of baseline in every scope has a cost of its own. Each rule would look at
everything the scope can see, privately, for each connected developer. Then it would fire again
in every scope, on every change to baseline.

## A write to an inherited object is refused

Viff refuses the write. It does not pass the write through to baseline, and it does not copy
the object into the scope. Either way, the two halves of the scope would disagree. The act can
land only on the live thing, which belongs to baseline. The record that the act leaves would
land in the overlay. A gate answered in this way would be delivered in baseline, and recorded
as answered in the scope alone. The record of baseline would still say pending.
