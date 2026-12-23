// Package compose reads the parts of a user's Compose file that an app drill
// needs, and refuses the rest.
//
// The user's file is never handed to Docker. Reduce checks every field of
// the chosen services first: a field is used, deliberately left out, or a
// reason to refuse the file. What is left goes into a new, smaller file, and
// only that one is given to "docker compose config", which spells out
// Compose's many short forms. Read turns the answer into an App.
//
// Errors name services, fields and variables, never their values, because
// values can be secrets and errors end up in reports.
package compose
