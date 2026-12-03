// Package asking puts a rule's gates to their answerers.
//
// ASK: Ask returns one verdict for all of a rule's gates. A question is withdrawn from in front of people while a suspension holds its subject and asked
// again when it lifts, and is dropped when the rule stops selecting the subject. The caller
// learns whether the gates were asked at all, and if so whether to proceed.
package asking
