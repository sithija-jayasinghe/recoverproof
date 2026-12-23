// Package docker runs a drill's containers with the docker program, on a
// network that cannot reach anything outside the drill, and removes them.
//
// Everything a drill creates carries the drill's own label, and only
// labelled things are ever stopped or removed. That is what keeps a live
// copy of the same app, on the same machine, out of reach.
package docker
