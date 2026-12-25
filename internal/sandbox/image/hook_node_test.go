package image

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWithNodeCreatesOrExtendsAManagedProjectDockerfile(t *testing.T) {
	for name, existing := range map[string]string{
		"none":         "",
		"blank":        " \n",
		"managed":      "FROM agents-sandbox/runner-base:latest\n\nRUN echo hi\n",
		"docker base":  "FROM agents-sandbox/runner-base-docker:latest\n",
		"no newline":   "FROM agents-sandbox/runner-base:latest",
		"named stage":  "FROM golang AS build\nFROM agents-sandbox/runner-base:latest\n",
		"USER comment": "FROM agents-sandbox/runner-base:latest\n# USER dev\n",
	} {
		updated, ok := WithNode([]byte(existing))

		require.True(t, ok, name)
		require.True(t, ProvidesNode(updated), name)
		require.True(t, strings.HasSuffix(string(updated), "\n"+NodeBlock), name)
		require.True(t, strings.HasPrefix(string(updated), strings.TrimRight(existing, " \n")), name)
	}
}

func TestWithNodeStartsANewFileOnTheManagedBase(t *testing.T) {
	updated, ok := WithNode(nil)

	require.True(t, ok)
	require.Equal(t, "FROM agents-sandbox/runner-base:latest\n"+NodeBlock, string(updated))
}

func TestWithNodeLeavesWhatItCannotExtendSafely(t *testing.T) {
	for name, existing := range map[string]string{
		"own base":     "FROM alpine\n",
		"user":         "FROM agents-sandbox/runner-base:latest\nuser dev\n",
		"continuation": "FROM agents-sandbox/runner-base:latest\nRUN echo \\\n",
		"no FROM":      "RUN echo hi\n",
	} {
		_, ok := WithNode([]byte(existing))

		require.False(t, ok, name)
	}
}

func TestWithNodeSeparatesTheBlockWithOneBlankLine(t *testing.T) {
	const from = "FROM agents-sandbox/runner-base:latest"
	for _, existing := range []string{from, from + "\n"} {
		updated, ok := WithNode([]byte(existing))

		require.True(t, ok)
		require.Equal(t, from+"\n\n"+NodeBlock, string(updated), "%q", existing)
	}
}

func TestProvidesNodeCountsOnlyTheFinalStage(t *testing.T) {
	const base = "FROM agents-sandbox/runner-base\n"
	for dockerfile, want := range map[string]bool{
		base + NodeBlock:        true,
		base + NodeBlock + base: false,
	} {
		if got := ProvidesNode([]byte(dockerfile)); got != want {
			t.Errorf("ProvidesNode(%q) = %v, want %v", dockerfile, got, want)
		}
	}
}

func TestWithNodeSeesAContinuationBehindCommentsAndBlankLines(t *testing.T) {
	const base = "FROM agents-sandbox/runner-base\n"
	for dockerfile, want := range map[string]bool{
		base + "RUN true \\\n# note\n\n": false,
		base + "RUN true\n# C:\\\n":      true,
	} {
		if _, ok := WithNode([]byte(dockerfile)); ok != want {
			t.Errorf("WithNode(%q) ok = %v, want %v", dockerfile, ok, want)
		}
	}
}

func TestProvidesNodeSeesTheCommonWaysToBringNode(t *testing.T) {
	const base = "FROM agents-sandbox/runner-base\n"
	for _, dockerfile := range []string{
		"FROM node:24\n",
		"FROM docker.io/library/node:24-slim",
		"FROM cimg/node@sha256:" + strings.Repeat("a", 64),
		base + "RUN apt-get install -y nodejs\n",
		base + "run apt-get install -y nodejs=22.* git\n",
		base + "RUN apt-get -qq install npm&& true\n",
		"FROM alpine\nRUN apk add --no-cache nodejs",
		base + "RUN curl -fsSL https://deb.nodesource.com/setup_24.x | bash - && \\\n  apt-get install -y \\\n# js\n  nodejs\n",
		base + "RUN <<EOF\napt-get update\napt-get install -y nodejs\nEOF\n",
		base + "RUN apt-get install npm\nRUN true\nCOPY a b\n",
		"FROM debian AS Tools\nRUN apt-get install -y nodejs\nFROM tools\nRUN true\n",
		base + "RUN DEBIAN_FRONTEND=noninteractive apt-get install -y nodejs\n",
		base + "RUN --network=host sudo apt-get install -y nodejs\n",
		base + "RUN set -e; if true; then apt-get install -y nodejs; fi\n",
		base + "RUN <<EOF\n  apt-get install -y nodejs\nEOF\n",
	} {
		require.True(t, ProvidesNode([]byte(dockerfile)), dockerfile)
	}
}

func TestProvidesNodeIgnoresWhatOnlyMentionsNode(t *testing.T) {
	const base = "FROM agents-sandbox/runner-base\n"
	for _, dockerfile := range []string{
		"",
		base,
		"FROM example.com/node-exporter\n",
		"FROM $BASE\n",
		base + "RUN command -v npm || true\n",
		base + "RUN echo 'apt-get install nodejs'\n",
		base + "RUN echo apt-get install nodejs\n",
		base + "RUN curl -fsSLO https://nodejs.org/dist/v24.0.0/node-v24.0.0-linux-x64.tar.xz\n",
		base + "RUN tar -xf node-v24.0.0-linux-x64.tar.xz -C /tmp\n",
		"FROM agents-sandbox/runner-base AS tools\nRUN apt-get install -y nodejs\nFROM tools\nRUN true\n",
		base + "RUN apt-get purge -y nodejs npm\n",
		base + "RUN apt-get install -y curl # not nodejs\n",
		base + "RUN apt-get install -y curl && echo no nodejs here\n",
		base + "RUN apt-get install -y nodejs-doc\n",
		base + "RUN <<EOF\napt-get install -y curl\necho nodejs\nEOF\n",
		base + "RUN <<EOF\n# apt-get install nodejs\nEOF\n",
		base + "# RUN apt-get install nodejs\n",
		base + "COPY <<EOF /hint\napt-get install nodejs\nEOF\n",
		base + "ENV PACKAGES nodejs\n",
		"FROM node:24 AS build\n" + base,
	} {
		require.False(t, ProvidesNode([]byte(dockerfile)), dockerfile)
	}
}
