// Package causal places each commit the engine writes in the chain of writes that caused it, and
// stops a chain that grows past its cap.
package causal
