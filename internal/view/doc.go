// Package view shapes the launcher's sandbox-domain objects for list, inspect,
// and report output: it implements cliout.Printer for sandboxes, runner images,
// and home volumes, renders inspect details, and builds the inspect, prune, and
// compact JSON DTOs. Keeping these here leaves cliout the generic renderer that
// imports no domain package.
package view
