//go:build windows

package app

import (
	"context"
	"fmt"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	updatepkg "github.com/apimgr/zipcodes/src/update"
	"golang.org/x/sys/windows/svc"
)

func runAsWindowsService(ctx context.Context, cfg config.ServerConfig) (bool, error) {
	isService, err := svc.IsWindowsService()
	if err != nil {
		return false, fmt.Errorf("detect Windows service process: %w", err)
	}
	if !isService {
		return false, nil
	}
	if err := updatepkg.MarkWindowsServiceProcess(); err != nil {
		return true, fmt.Errorf("mark Windows service process: %w", err)
	}
	handler := &windowsServiceHandler{ctx: ctx, cfg: cfg}
	if err := svc.Run("zipcodes", handler); err != nil {
		return true, fmt.Errorf("run Windows service: %w", err)
	}
	if handler.runErr != nil {
		return true, fmt.Errorf("Windows service application failed: %w", handler.runErr)
	}
	return true, nil
}

type windowsServiceHandler struct {
	ctx    context.Context
	cfg    config.ServerConfig
	runErr error
}

func (handler *windowsServiceHandler) Execute(args []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	if err := updatepkg.ApplyWindowsServiceArguments(args); err != nil {
		handler.runErr = err
		return false, 1
	}
	ctx, cancel := context.WithCancel(handler.ctx)
	defer cancel()

	status <- svc.Status{State: svc.StartPending, WaitHint: uint32(30 * time.Second / time.Millisecond)}
	finished := make(chan error, 1)
	go func() {
		finished <- runDirect(ctx, handler.cfg)
	}()

	currentStatus := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	status <- currentStatus
	for {
		select {
		case err := <-finished:
			handler.runErr = err
			if err != nil {
				return false, 1
			}
			return false, 0
		case request, ok := <-requests:
			if !ok {
				cancel()
				err := <-finished
				handler.runErr = err
				if err != nil {
					return false, 1
				}
				return false, 0
			}
			switch request.Cmd {
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending, WaitHint: uint32(30 * time.Second / time.Millisecond)}
				cancel()
				err := <-finished
				handler.runErr = err
				if err != nil {
					return false, 1
				}
				return false, 0
			case svc.Interrogate:
				status <- currentStatus
			}
		case <-handler.ctx.Done():
			status <- svc.Status{State: svc.StopPending, WaitHint: uint32(30 * time.Second / time.Millisecond)}
			cancel()
			err := <-finished
			handler.runErr = err
			if err != nil {
				return false, 1
			}
			return false, 0
		}
	}
}
