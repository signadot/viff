// Package edge is the condition's half of a firing.
//
// SELECT: Rises answers the subjects a rule's condition names at a commit, once per (rule,
// commit): a commit already evaluated answers nothing. A commit that changed only the rule's own
// bookkeeping answers nothing either. It reads; it fires nothing.
package edge
