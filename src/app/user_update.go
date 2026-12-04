package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/apimgr/zipcodes/src/svcmgr"
	updatepkg "github.com/apimgr/zipcodes/src/update"
)

const userUpdateReadinessTimeout = 90 * time.Second

func superviseUserUpdate(installer updatepkg.Installer, version string) (bool, error) {
	attempt := installer
	attempt.CurrentVersion = version
	if err := attempt.SetPendingAttempt(version); err != nil {
		return false, fmt.Errorf("prepare user update attempt: %w", err)
	}
	if !svcmgr.UserServiceActive() {
		return false, nil
	}

	restartErr := svcmgr.Restart()
	ctx, cancel := context.WithTimeout(context.Background(), userUpdateReadinessTimeout)
	defer cancel()
	readyErr := attempt.WaitForUpdateReady(ctx, version, 250*time.Millisecond)
	if readyErr == nil {
		result, err := attempt.RecoverPendingUpdate("")
		if err != nil {
			return true, fmt.Errorf("finalize ready user update: %w", err)
		}
		if !result.Finalized {
			return true, errors.New("ready user update was not finalized")
		}
		return true, nil
	}
	failure := errors.Join(restartErr, fmt.Errorf("updated user service did not become ready: %w", readyErr))
	pending, pendingErr := attempt.PendingStateExists()
	if pendingErr != nil {
		return true, errors.Join(failure, fmt.Errorf("inspect user update after readiness timeout: %w", pendingErr))
	}
	if !pending {
		return true, failure
	}
	if err := svcmgr.Stop(); err != nil {
		return true, errors.Join(failure, fmt.Errorf("stop failed user service: %w", err))
	}
	result, rollbackErr := attempt.RecoverPendingUpdate("")
	if rollbackErr != nil {
		previous := installer
		previousResult, previousErr := previous.RecoverPendingUpdate("")
		if previousErr == nil && previousResult.RollbackComplete {
			result = previousResult
			rollbackErr = nil
		}
	}
	if rollbackErr != nil {
		return true, errors.Join(failure, fmt.Errorf("roll back failed user update: %w", rollbackErr))
	}
	if !result.RollbackRestart && !result.RollbackComplete {
		pending, pendingErr := installer.PendingStateExists()
		if pendingErr != nil {
			return true, errors.Join(failure, fmt.Errorf("inspect completed user update recovery: %w", pendingErr))
		}
		if pending {
			return true, errors.Join(failure, errors.New("failed user update did not enter rollback"))
		}
		if err := svcmgr.Start(); err != nil {
			return true, errors.Join(failure, fmt.Errorf("start service after completed recovery: %w", err))
		}
		return true, failure
	}
	if err := svcmgr.Start(); err != nil {
		return true, errors.Join(failure, fmt.Errorf("start restored user service: %w", err))
	}
	return true, failure
}
