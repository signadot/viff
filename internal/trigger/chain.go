package trigger

// A CHAIN is the kpath of an action inside its trigger — `review`, `review.onDone`,
// `review.seq[2].onFailed`. It is the join key the whole model hangs off: it names a spawned
// task (the id is `<chain>@<subject>`), it is published on the task entity, and it is a
// LOOKUP KEY back into the charter, which is what rules.Navigate makes good on.
//
// It has two renderings, and the reason is not aesthetics:
//
//	canonical   review.seq[2].onFailed    a real kpath — parses, prefix-matches, types its
//	                                      segments (a field is a field, an index an index)
//	id form     review.seq.2.onFailed     what goes in a task id
//
// The id cannot carry brackets. Under zsh `review.seq[2]@demo:pr:1` dies with "no matches
// found" BEFORE viff runs, and ids are pasted back onto command lines constantly — the same
// principle a task id follows. The flattening is lossless because
// Action's field set is closed: a segment following `seq` is an element, everything else is a
// field name, so nothing has to be guessed.
