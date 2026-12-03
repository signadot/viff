// Package writes is the one door the engine writes to the store through: every write is confined
// to the engine's subtree, attributed to its cause, and refused where a suspension holds it.
package writes
