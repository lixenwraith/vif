//go:build !linux

package main

// readNode tells nothing of a machine this build does not read: -carry, or its
// default, bounds the router there.
func readNode() node { return node{} }
