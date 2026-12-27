package inventory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type anyMap = map[string]interface{}

// The FROM that counts is the one of the stage that Compose builds, with the arguments that a
// FROM sees. What nobody can know for sure is no image.
func TestBaseImage(t *testing.T) {
	stages := "ARG NODE=20\nFROM --platform=$BUILDPLATFORM node:${NODE}-slim AS Base\nARG NODE=1\nFROM node:$NODE AS tools\nFROM base AS deps\nRUN npm ci\nFROM nginx:1.27 AS web\nFROM deps AS runner\n"
	for _, c := range []struct {
		text, target string
		args         anyMap
		want         string
	}{
		{"# FROM python\n\nfrom node:22-alpine\nCOPY . .\nCMD [\"node\"]\n", "", nil, "node:22-alpine"},
		{stages, "", nil, "node:20-slim"}, // through the stages
		{stages, "WEB", nil, "nginx:1.27"},
		{stages, "tools", nil, "node:20"},
		{stages, "gone", nil, ""},
		{stages, "", anyMap{"NODE": "24"}, "node:24-slim"},
		{stages, "", anyMap{"NODE": nil}, "node:20-slim"},
		{stages, "", anyMap{"NODE": "24 && x"}, ""},
		{stages, "web", anyMap{"NODE": "24 && x"}, "nginx:1.27"}, // another stage
		{"ARG BASE=\"golang:1.26\"\r\nARG EMPTY\r\nFROM ${BASE} AS build\r\nFROM ${EMPTY:-alpine:3.20}\r\n", "", nil, "alpine:3.20"},
		{"ARG BASE='golang:1.26'\nFROM ${BASE} AS build\nFROM scratch\n", "build", nil, "golang:1.26"},
		// arguments: one uses another, an empty one is not a missing one, and a FROM sees none of a stage
		{"ARG MAJOR=22\nARG BASE=node:${MAJOR}-slim\nFROM ${BASE}\n", "", nil, "node:22-slim"},
		{"ARG MAJOR=22\nARG BASE=node:${MAJOR}-slim\nFROM ${BASE}\n", "", anyMap{"MAJOR": "24"}, "node:24-slim"},
		{"ARG TAG=20\nFROM node:${TAG:-22}\n", "", anyMap{"TAG": ""}, "node:22"},
		{"ARG TAG=20\nFROM node:${TAG:-22}\n", "", nil, "node:20"},
		{"ARG ONE=1 VARIANT=\nFROM node:22$VARIANT\n", "", nil, "node:22"},
		{"FROM ${LABEL:-node:22}\nARG LABEL\nLABEL version=$LABEL\n", "", anyMap{"LABEL": "release-candidate"}, "node:22"},
		{"ARG LABEL\nFROM node:$LABEL\n", "", anyMap{"LABEL": "22"}, "node:22"},
		{"ARG LABEL\nFROM node:$LABEL\n", "", nil, ""},
		{"FROM node:$LABEL\n", "", anyMap{"LABEL": "22"}, ""},
		{"ARG A=20\nARG A=$B\nFROM node:$A\n", "", nil, ""}, {"ARG A=2$B\nFROM node:${A:-7}\n", "", nil, ""},
		{"ARG REGISTRY_TOKEN=x\nFROM ${REGISTRY_TOKEN}\n", "", anyMap{"REGISTRY_TOKEN": "s3cret"}, ""},
		{"ARG REGISTRY_TOKEN=s3cret\nARG BASE=$REGISTRY_TOKEN/node\nFROM ${BASE}\n", "", nil, ""},
		// text under an instruction is no instruction
		{"FROM node:22\nCOPY <<EOF /notes <<-'SQL' /more\nFROM postgres:17\n EOF\nEOF\nFROM mysql:9\n\tSQL\nRUN true\n", "", nil, "node:22"},
		{"FROM node:22\nRUN <<EOF\nFROM postgres:17\n\tEOF\n", "", nil, ""},
		{"FROM node:22\nRUN echo '<<EOF'\nFROM postgres:17\nRUN <<EOF\necho hello\nEOF\n", "", nil, "postgres:17"}, // a quoted text opens nothing
		{"FROM node:22\nRUN [\"echo\", \"<<EOF\"]\nRUN echo \"a \\\" <<EOF\" && cat<<EOF\nFROM redis:7\n", "", nil, "redis:7"},
		{"FROM node:22\nONBUILD RUN <<EOF\nFROM redis:7\nEOF\n", "", nil, "node:22"},
		{"FROM node:22\nRUN python3 - 3<<\"EOF\" | tee x\nFROM postgres:17\nEOF\nFROM redis:7\n", "", nil, "redis:7"},
		{"FROM node:22\nRUN echo it's <<EOF\nFROM postgres:17\nEOF\n", "", nil, ""},
		{"FROM node:22\nRUN <<EOF\necho\nEOF\nFROM redis:7\n", "", nil, "redis:7"},
		{"FROM node:22\nRUN select \\\n  FROM postgres:17 \\  \n  FROM mysql:9\n", "", nil, "node:22"},
		{"FROM node:22\nRUN <<EOF\nC:\\\nEOF\nFROM redis:7\n", "", nil, "redis:7"},
		{"FROM \\\n  docker.io/library/postgres:17@sha256:abc123\n", "", nil, "docker.io/library/postgres:17"},
		{"FROM node:22\n  # C:\\\nFROM redis:7 \\\n# its name\n AS cache", "cache", nil, "redis:7"}, // a comment never goes on
		{"FROM redis:7 \\", "", nil, "redis:7"}, {"\ufeffFROM node:22 AS base\r\nRUN <<EOF\r\nFROM redis:7\r\nEOF\r\nFROM base\r\n", "", nil, "node:22"},
		// what this does not read
		{"# escape=`\nFROM node:22\n", "", nil, ""},
		{"FROM ${A:-${B}}\n", "", nil, ""}, {"ARG A=x\nFROM ${A%x}node\n", "", nil, ""}, {"FROM user:pass@example.com/node\n", "", nil, ""},
		{"FROM redis:7 AS\n", "", nil, "redis:7"}, {"FROM redis:7\nFROM --platform=linux/amd64\n", "", nil, ""}, {"FROM\n", "", nil, ""}, {"", "", nil, ""},
	} {
		if got := baseImage(c.text, c.target, c.args); got != c.want {
			t.Errorf("%q, target %q, %v: %q, want %q", c.text, c.target, c.args, got, c.want)
		}
	}
}

// The name of a built image is from stackfork, so the picture comes from the Dockerfile in the
// checkout, and from no other folder. Kind stays empty: addresses and variables follow from it.
func TestBuiltFrom(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	t.Chdir(other) // where the dashboard began
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "Dockerfile"), "FROM node:22-alpine\n")
	write(filepath.Join(root, "api", "Dockerfile.dev"), "FROM python:3.13\n")
	write(filepath.Join(root, "large"), "FROM node:22\n"+strings.Repeat("#\n", 1<<17))
	write(filepath.Join(other, "Dockerfile"), "FROM postgres:17\n")
	if err := os.Symlink(filepath.Join(other, "Dockerfile"), filepath.Join(root, "link")); err != nil {
		t.Log(err) // Windows without the right to make one: the file is not there, which is "" too
	}
	for _, c := range []struct {
		build      interface{}
		base, logo string
	}{
		{anyMap{"context": root}, "node:22-alpine", "node"}, {anyMap{"context": "."}, "node:22-alpine", "node"}, {anyMap{}, "node:22-alpine", "node"},
		{anyMap{"context": filepath.Join(root, "api"), "dockerfile": "Dockerfile.dev"}, "python:3.13", "python"},
		{anyMap{"context": filepath.Join(root, "api"), "dockerfile": filepath.Join(root, "Dockerfile")}, "node:22-alpine", "node"},
		{anyMap{"context": root, "dockerfile_inline": "FROM alpine:3.20\n"}, "alpine:3.20", ""},
		{anyMap{"context": other}, "", ""}, {anyMap{"context": root, "dockerfile": filepath.Join(other, "Dockerfile")}, "", ""}, {anyMap{"context": root, "dockerfile": "link"}, "", ""},
		{anyMap{"context": root, "dockerfile": "large"}, "", ""}, {anyMap{"context": root, "dockerfile": "api"}, "", ""}, {anyMap{"context": root, "dockerfile": "gone"}, "", ""},
		{anyMap{"context": "https://example.com/a.git"}, "", ""}, {".", "", ""}, {nil, "", ""},
	} {
		var svc Service
		fillServiceDetails(&svc, root, anyMap{"image": "sf-web-0a1b2c3d4e5f-app:dev", "build": c.build})
		if svc.Base != c.base || svc.Logo() != c.logo || svc.Kind != "" || svc.Image != "sf-web-0a1b2c3d4e5f-app:dev" {
			t.Errorf("%v: %q, %q (kind %q), want %q, %q", c.build, svc.Base, svc.Logo(), svc.Kind, c.base, c.logo)
		}
	}
	// what the name of the image says comes first, and an image that nobody builds has no base
	for _, c := range []struct {
		raw  anyMap
		want string
	}{
		{anyMap{"image": "acme/postgres:17", "build": anyMap{"context": root}}, "postgres postgres node:22-alpine"}, {anyMap{"image": "redis:7"}, "redis redis "}, {anyMap{"build": anyMap{"context": root}}, " node node:22-alpine"},
	} {
		var svc Service
		if fillServiceDetails(&svc, root, c.raw); svc.Kind+" "+svc.Logo()+" "+svc.Base != c.want {
			t.Errorf("%v: %q %q %q, want %q", c.raw, svc.Kind, svc.Logo(), svc.Base, c.want)
		}
	}
	var svc Service
	if fillServiceDetails(&svc, "", anyMap{"build": anyMap{}}); svc.Base != "" {
		t.Errorf("without a checkout: %q", svc.Base)
	}
}
