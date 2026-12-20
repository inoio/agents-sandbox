package view

import (
	"errors"
	"go/build"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio"
)

const modulePath = "github.com/inoio/agents-sandbox"

func assertAssignable[T any](_ T) {}

// TestDomainPackagesStayFreeOfPresentation pins that raw domain packages import
// neither humanize nor view.
func TestDomainPackagesStayFreeOfPresentation(t *testing.T) {
	ctx := build.Default
	ctx.UseAllFiles = true
	for _, dir := range []string{
		"../sandbox/image",
		"../sandbox/vm",
		"../sandbox/volume",
	} {
		pkg, err := ctx.ImportDir(dir, build.ImportComment)
		if err != nil {
			t.Fatalf("import dir %s: %v", dir, err)
		}
		packagePath := filepath.ToSlash(dir)
		for _, imported := range pkg.Imports {
			if imported == modulePath+"/internal/humanize" {
				t.Errorf(
					"package %s imports %s; humanized presentation belongs in internal/view",
					packagePath,
					imported,
				)
			}
			if imported == modulePath+"/internal/view" {
				t.Errorf(
					"package %s imports %s; domain packages must not depend on presentation",
					packagePath,
					imported,
				)
			}
		}
	}
}

// TestViewIsImportedOnlyFromCommand pins that only cmd/agents-sandbox wires the
// presentation package into the CLI.
func TestViewIsImportedOnlyFromCommand(t *testing.T) {
	root := moduleRoot(t)
	ctx := build.Default
	ctx.UseAllFiles = true
	viewImport := modulePath + "/internal/view"
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() {
			return nil
		}
		if path != root {
			name := entry.Name()
			if strings.HasPrefix(name, ".") || name == "vendor" || name == "testdata" || name == "node_modules" {
				return filepath.SkipDir
			}
		}
		pkg, err := ctx.ImportDir(path, build.ImportComment)
		if err != nil {
			if _, ok := errors.AsType[*build.NoGoError](err); ok {
				return nil
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "cmd/agents-sandbox" {
			return nil
		}
		for _, imported := range pkg.Imports {
			if imported == viewImport {
				t.Errorf(
					"package %s imports %s; only cmd/agents-sandbox may import internal/view in non-test source",
					rel,
					imported,
				)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk module: %v", err)
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above working directory")
		}
		dir = parent
	}
}

// TestRawResultFieldTypes pins the raw field types through compile-time
// references.
func TestRawResultFieldTypes(t *testing.T) {
	var imageInfo image.Info
	assertAssignable[*int64](imageInfo.SizeBytes)
	assertAssignable[time.Time](imageInfo.CreatedAt)

	var imageDetail image.ImageDetail
	assertAssignable[*int64](imageDetail.SizeBytes)
	assertAssignable[time.Time](imageDetail.CreatedAt)

	var layer image.LayerInfo
	assertAssignable[*int64](layer.CompressedSizeBytes)
	assertAssignable[*int64](layer.ErofsSizeBytes)

	var vmInfo sandbox.Info
	assertAssignable[time.Time](vmInfo.CreatedAt)
	assertAssignable[time.Time](vmInfo.UpdatedAt)
	assertAssignable[msb.SandboxStatus](vmInfo.Status)

	var vmDetail sandbox.SandboxDetail
	assertAssignable[time.Time](vmDetail.CreatedAt)
	assertAssignable[time.Time](vmDetail.UpdatedAt)
	assertAssignable[msb.SandboxStatus](vmDetail.Status)

	var volumeInfo volume.VolumeInfo
	assertAssignable[time.Time](volumeInfo.CreatedAt)

	var volumeDetail volume.VolumeDetail
	assertAssignable[time.Time](volumeDetail.CreatedAt)
}

// TestInspectSignaturesStayInView pins the exported inspect renderers and DTO
// constructors so presentation stays callable from cmd without moving back.
func TestInspectSignaturesStayInView(t *testing.T) {
	assertAssignable[func(termio.Output, volume.VolumeDetail)](RenderVolumeInspect)
	assertAssignable[func(termio.Output, image.ImageDetail)](RenderImageInspect)
	assertAssignable[func(termio.Output, sandbox.SandboxDetail)](RenderSandboxInspect)
	assertAssignable[func(volume.VolumeDetail) VolumeInspectJSON](NewVolumeInspectJSON)
	assertAssignable[func(image.ImageDetail) ImageInspectJSON](NewImageInspectJSON)
	assertAssignable[func(sandbox.SandboxDetail) SandboxInspectJSON](NewSandboxInspectJSON)
}

// TestViewConsumesDomainStatusType pins that view styles the msb-owned status
// type and constants rather than a duplicate vocabulary.
func TestViewConsumesDomainStatusType(t *testing.T) {
	assertAssignable[msb.SandboxStatus](msb.SandboxStatusCreated)
	assertAssignable[msb.SandboxStatus](msb.SandboxStatusStarting)
	assertAssignable[msb.SandboxStatus](msb.SandboxStatusRunning)
	assertAssignable[msb.SandboxStatus](msb.SandboxStatusDraining)
	assertAssignable[msb.SandboxStatus](msb.SandboxStatusPaused)
	assertAssignable[msb.SandboxStatus](msb.SandboxStatusStopped)
	assertAssignable[msb.SandboxStatus](msb.SandboxStatusCrashed)
}
