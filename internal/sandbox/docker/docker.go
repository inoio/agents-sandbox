package docker

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// Client is the exported interface for Docker API operations.
type Client interface {
	DialHijack(
		ctx context.Context,
		url, protocol string,
		meta map[string][]string,
	) (net.Conn, error)
	ImageBuild(
		ctx context.Context,
		buildContext io.Reader,
		options client.ImageBuildOptions,
	) (client.ImageBuildResult, error)
	ImageInspect(
		ctx context.Context,
		imageID string,
		inspectOpts ...client.ImageInspectOption,
	) (client.ImageInspectResult, error)
	ImageList(
		ctx context.Context,
		opts client.ImageListOptions,
	) (client.ImageListResult, error)
	ImageSave(
		ctx context.Context,
		imageIDs []string,
		saveOpts ...client.ImageSaveOption,
	) (client.ImageSaveResult, error)
	ImageRemove(
		ctx context.Context,
		imageID string,
		opts client.ImageRemoveOptions,
	) (client.ImageRemoveResult, error)
	ImagePull(
		ctx context.Context,
		ref string,
		opts client.ImagePullOptions,
	) (client.ImagePullResponse, error)
	ReadImageFile(ctx context.Context, imageRef, filePath string) ([]byte, error)
	Ping(ctx context.Context, opts client.PingOptions) (client.PingResult, error)
}

var Get = func() Client {
	return &realDockerClient{}
}

// RealClient returns a Client backed by the real moby client, bypassing the
// fail-fast Get installed under tests. Integration tests opt back into the real
// docker daemon with it.
//
//deadcode:ignore reason="integration tests opt back into the real docker daemon"
func RealClient() Client { return &realDockerClient{} }

var (
	mobyClient     *client.Client
	mobyClientOnce sync.Once
	errMobyClient  error
)

// ensureMobyClient lazily creates the shared moby client. It is a package var so
// a unit test can force the construction failure branch the real methods guard
// on, without a docker daemon.
var ensureMobyClient = func() error {
	mobyClientOnce.Do(func() {
		mobyClient, errMobyClient = client.New(clientOptions()...)
	})
	return errMobyClient
}

type realDockerClient struct{}

func (realDockerClient) DialHijack(
	ctx context.Context,
	url, protocol string,
	meta map[string][]string,
) (net.Conn, error) {
	if err := ensureMobyClient(); err != nil {
		return nil, err
	}
	return mobyClient.DialHijack(ctx, url, protocol, meta)
}

// ImageBuild sends the docker CLI credentials of every registry with the build,
// as docker build does for the classic builder.
func (realDockerClient) ImageBuild(
	ctx context.Context,
	buildContext io.Reader,
	options client.ImageBuildOptions,
) (client.ImageBuildResult, error) {
	if err := ensureMobyClient(); err != nil {
		return client.ImageBuildResult{}, err
	}
	options.AuthConfigs = buildRegistryAuths()
	return mobyClient.ImageBuild(ctx, buildContext, options)
}

func (realDockerClient) ImageInspect(
	ctx context.Context,
	imageID string,
	inspectOpts ...client.ImageInspectOption,
) (client.ImageInspectResult, error) {
	if err := ensureMobyClient(); err != nil {
		return client.ImageInspectResult{}, err
	}
	return mobyClient.ImageInspect(ctx, imageID, inspectOpts...)
}

func (realDockerClient) ImageRemove(
	ctx context.Context,
	imageID string,
	opts client.ImageRemoveOptions,
) (client.ImageRemoveResult, error) {
	if err := ensureMobyClient(); err != nil {
		return client.ImageRemoveResult{}, err
	}
	return mobyClient.ImageRemove(ctx, imageID, opts)
}

func (realDockerClient) ImageList(
	ctx context.Context,
	opts client.ImageListOptions,
) (client.ImageListResult, error) {
	if err := ensureMobyClient(); err != nil {
		return client.ImageListResult{}, err
	}
	return mobyClient.ImageList(ctx, opts)
}

func (realDockerClient) ImageSave(
	ctx context.Context,
	imageIDs []string,
	saveOpts ...client.ImageSaveOption,
) (client.ImageSaveResult, error) {
	if err := ensureMobyClient(); err != nil {
		return nil, err
	}
	return mobyClient.ImageSave(ctx, imageIDs, saveOpts...)
}

// ImagePull sends the docker CLI credentials for the registry ref names, as
// docker pull does.
func (realDockerClient) ImagePull(
	ctx context.Context,
	ref string,
	opts client.ImagePullOptions,
) (client.ImagePullResponse, error) {
	if err := ensureMobyClient(); err != nil {
		return nil, err
	}
	opts.RegistryAuth = pullRegistryAuth(ref)
	return mobyClient.ImagePull(ctx, ref, opts)
}

// containerRemoveTimeout bounds the best-effort removal attempt for the
// temporary container ReadImageFile creates. A daemon error or timeout can
// still leave the container behind; ReadImageFile discards the removal error.
const containerRemoveTimeout = 10 * time.Second

// ReadImageFile reads one regular file from the image's filesystem without
// starting a container. It creates a stopped container from the image, copies
// the file out as a tar archive, and makes a bounded, best-effort attempt to
// force-remove the container under a context detached from the caller, so
// removal still runs when the read's context is cancelled; a removal failure
// can leave the container behind and is discarded. A missing file reports a
// Docker not-found error; an absent image wraps ErrImageNotFound alongside
// Docker's not-found error.
func (realDockerClient) ReadImageFile(
	ctx context.Context,
	imageRef, filePath string,
) ([]byte, error) {
	if err := ensureMobyClient(); err != nil {
		return nil, err
	}
	// A placeholder command lets ContainerCreate succeed for images with
	// neither CMD nor ENTRYPOINT; the container is never started.
	created, err := mobyClient.ContainerCreate(ctx, client.ContainerCreateOptions{
		//exhaustruct:ignore // only a placeholder command is needed; the container is never started
		Config:           &container.Config{Cmd: []string{"/"}},
		HostConfig:       nil,
		NetworkingConfig: nil,
		Platform:         nil,
		Name:             "",
		Image:            imageRef,
	})
	if err != nil {
		if IsNotFound(err) {
			return nil, fmt.Errorf("%w: create container for image %s: %w", ErrImageNotFound, imageRef, err)
		}
		return nil, fmt.Errorf("create container for image %s: %w", imageRef, err)
	}
	defer func() {
		removeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), containerRemoveTimeout)
		defer cancel()
		_, _ = mobyClient.ContainerRemove(removeCtx, created.ID, client.ContainerRemoveOptions{
			RemoveVolumes: true,
			RemoveLinks:   false,
			Force:         true,
		})
	}()
	archive, err := mobyClient.CopyFromContainer(ctx, created.ID, client.CopyFromContainerOptions{
		SourcePath: filePath,
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = archive.Content.Close() }()
	return readFileFromTar(archive.Content, filePath)
}

// readFileFromTar returns the contents of the regular file matching filePath
// in a tar archive produced by CopyFromContainer. The daemon names a copied
// file entry by its base name, while some paths keep the full name, so either
// spelling matches.
func readFileFromTar(archive io.Reader, filePath string) ([]byte, error) {
	wanted := path.Clean("/" + filePath)
	wantedBase := path.Base(wanted)
	reader := tar.NewReader(archive)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read archive for %s: %w", filePath, err)
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		normalized := path.Clean("/" + header.Name)
		if normalized != wanted && path.Clean(header.Name) != wantedBase {
			continue
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			return nil, fmt.Errorf("read %s from archive: %w", filePath, err)
		}
		return data, nil
	}
	return nil, fmt.Errorf("read image file %s: %w", filePath, cerrdefs.ErrNotFound.WithMessage("not found"))
}

func (realDockerClient) Ping(
	ctx context.Context,
	opts client.PingOptions,
) (client.PingResult, error) {
	if err := ensureMobyClient(); err != nil {
		return client.PingResult{}, err
	}
	return mobyClient.Ping(ctx, opts)
}
