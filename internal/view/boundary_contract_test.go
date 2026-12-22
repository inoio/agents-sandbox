package view

import (
	"go/build"
	"path/filepath"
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
