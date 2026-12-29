package transfer

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecidingRowsBelowUnreviewedParentsAreDocumented(t *testing.T) {
	t.Parallel()
	found := map[string]string{}
	for policyName, table := range policyTables() {
		for rowIndex, candidate := range table.rows {
			if candidate.decide == nil || len(candidate.path) < 2 {
				continue
			}
			for _, keyPath := range representativeRowPaths(t, table, candidate.path) {
				if decidingRowIndex(table, keyPath) != rowIndex {
					continue
				}
				parentPath := keyPath[:len(keyPath)-1]
				parent := table.decidingRow(parentPath)
				if parent.decide != nil || table.compareMode(parentPath) != CompareNone {
					continue
				}

				rowPath := spelledPath(candidate)
				exception := policyName + ":" + rowPath
				reason, documented := unreviewedParentExceptions[exception]
				require.True(t, documented, "%s row %s decides below unreviewed parent %s",
					policyName, rowPath, strings.Join(parentPath, "."))
				require.NotEmpty(t, reason, "%s row %s needs a reason", policyName, rowPath)
				found[exception] = reason
			}
		}
	}

	require.Equal(t, unreviewedParentExceptions, found, "remove exceptions when their nested decision is removed")
}

var unreviewedParentExceptions = map[string]string{
	"claude-code:mcpServers.*.headersHelper":                                                   "Refuse credential-producing helpers inside an otherwise unreviewed MCP server.",
	"claude-code:extraKnownMarketplaces|additionalMarketplaces.*.source.headersHelper":         "Refuse credential-producing helpers inside an otherwise unreviewed marketplace source.",
	"claude-code:extraKnownMarketplaces|additionalMarketplaces.*.source.plugins.headersHelper": "Refuse credential-producing helpers inside an otherwise unreviewed marketplace plugin list.",
	"codex:mcp_servers.*.headers_helper|http_headers_helper":                                   "Refuse credential-producing helpers inside an otherwise unreviewed MCP server.",
	"codex:otel.headers_helper|http_headers_helper":                                            "Refuse telemetry helpers that can produce credentials.",
}

func representativeRowPaths(t *testing.T, table rowTable, path []segment) [][]string {
	t.Helper()
	values := []string{
		"row-contract-key", "test-model", "sonnet", "opus", "gpt-5", "openai",
		"context7", "github", "bash", "read", "write", "edit", "x",
	}
	for _, candidate := range table.rows {
		for _, step := range candidate.path {
			values = append(values, step.names...)
		}
	}
	keyPath := make([]string, len(path))
	for index, step := range path {
		if len(step.names) > 0 {
			keyPath[index] = step.names[0]
			continue
		}
		keyPath[index] = "row-contract-key"
		if step.match != nil {
			matched := false
			for _, value := range values {
				if step.matches(value) {
					keyPath[index] = value
					matched = true
					break
				}
			}
			require.True(t, matched, "no representative for row segment %d", index)
		}
	}

	paths := [][]string{keyPath}
	for index, step := range path {
		if len(step.names) < 2 {
			continue
		}
		for _, name := range step.names[1:] {
			alternative := slices.Clone(keyPath)
			alternative[index] = name
			paths = append(paths, alternative)
		}
	}
	return paths
}

func decidingRowIndex(table rowTable, keyPath []string) int {
	for index, candidate := range table.rows {
		if candidate.matches(keyPath) {
			return index
		}
	}
	return -1
}

func TestOnlyCodexDeclaresSettingDependencies(t *testing.T) {
	t.Parallel()
	model := []string{"model"}

	require.Empty(t, claudeCodeTransferPolicy().(WriteBackPolicy).Dependencies(model))
	require.Empty(t, opencode2TransferPolicy().(WriteBackPolicy).Dependencies(model))
	require.NotEmpty(t, codexTransferPolicy().(WriteBackPolicy).Dependencies(model))
}
