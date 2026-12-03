// Package static reads a Go program that is instrumented with internal/lp,
// and the models it is instrumented against, and says what the code of each
// step may do. It does not run the program. STATIC.md is its design.
//
// The work is a line of stages. Each takes what the ones before it made and
// makes one documented value; none reaches back.
//
//	load     the program: packages, types, go/ssa
//	vocab    what the models declare: facts, steps, bindings
//	site     every call into lp in the code, as a fact or step of the vocabulary
//	calls    who may call whom
//	region   the code of each step: from its Begin to its End or Cancel
//	addr     where the address of each write to the store was made
//	summary  for each step, what its code may change
//	model    for each step, what the model's method changes
//	finding  where code, model and a recording disagree
//	report   all of it as text
//
// Two packages are beside the line. pkglp is the one place that knows what
// lp's own functions are called and what each is for. rule is the rules the
// instrumented code must keep for the reading to be possible, and what a
// breach of one looks like; a stage reports the breaches it is placed to see.
package static
