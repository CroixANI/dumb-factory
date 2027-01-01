package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dumb-factory/internal/repoid"
)

type LiveFactory struct {
	Repository string
	ControlAgents
}

func ReadLiveFactory(stateRoot, owner, repo string) (LiveFactory, error) {
	_, live, err := liveControlOwner(stateRoot, owner, repo)
	if err != nil {
		return LiveFactory{}, controlError(err)
	}
	return LiveFactory{Repository: live.Repository, ControlAgents: live.ControlAgents}, nil
}

func ListLiveFactories(stateRoot string) ([]LiveFactory, error) {
	app := filepath.Join(stateRoot, AppDirName)
	owners, err := repositoryDirs(app, repoid.ValidOwner)
	if err != nil {
		return nil, fmt.Errorf("list state directory: %w", err)
	}
	var live []LiveFactory
	var failures []error
	for _, owner := range owners {
		repos, err := repositoryDirs(filepath.Join(app, owner), repoid.ValidName)
		if err != nil {
			failures = append(failures, fmt.Errorf("list repositories of %s: %w", owner, err))
			continue
		}
		for _, repo := range repos {
			factory, err := ReadLiveFactory(stateRoot, owner, repo)
			switch {
			case err == nil:
				live = append(live, factory)
			case !errors.Is(err, ErrControlUnavailable):
				failures = append(failures, fmt.Errorf("read the running factory of %s/%s: %w", owner, repo, err))
			}
		}
	}
	return live, errors.Join(failures...)
}

func repositoryDirs(dir string, valid func(string) bool) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if name := entry.Name(); entry.IsDir() && valid(name) && name == strings.ToLower(name) {
			names = append(names, name)
		}
	}
	return names, nil
}

func liveControlOwner(stateRoot, owner, repo string) (resumeDir, controlOwner, error) {
	path, err := RepoDir(stateRoot, owner, repo)
	if err != nil {
		return resumeDir{}, controlOwner{}, err
	}
	dir, live, err := readLiveControlOwner(path, normalizedRepository(owner, repo))
	if errors.Is(err, os.ErrNotExist) {
		err = ErrControlUnavailable
	}
	return dir, live, err
}

func readLiveControlOwner(path, repository string) (resumeDir, controlOwner, error) {
	if _, err := os.Lstat(filepath.Join(path, controlMailboxDir)); err != nil {
		return resumeDir{}, controlOwner{}, err
	}
	dir, err := openMailboxDir(path, controlMailboxDir, maxControlJSON, false)
	if err != nil {
		return resumeDir{}, controlOwner{}, err
	}
	if err := dir.probeControlLock(); err != nil {
		return resumeDir{}, controlOwner{}, err
	}
	live, err := dir.readControlOwner(repository)
	return dir, live, err
}

func (d resumeDir) readControlOwner(repository string) (controlOwner, error) {
	var owner controlOwner
	if err := d.read(resumeOwnerFile, &owner, controlOwnerFields); err != nil {
		return controlOwner{}, err
	}
	if owner.Version != controlVersion || owner.Repository != repository || !validResumeToken(owner.Generation) {
		return controlOwner{}, errInvalidResumeJSON
	}
	return owner, nil
}

func (d resumeDir) acquireControlLock() (*os.File, error) {
	path := filepath.Join(d.path, controlLockFile)
	if _, err := privateResumeEntry(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, FilePerm)
	if err != nil {
		return nil, err
	}
	err = lockFile(f)
	for deadline := time.Now().Add(controlLockTimeout); errors.Is(err, ErrRepoLocked) && time.Now().Before(deadline); {
		time.Sleep(controlLockRetry)
		err = lockFile(f)
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return f, nil
}

func (d resumeDir) probeControlLock() error {
	path := filepath.Join(d.path, controlLockFile)
	if _, err := privateResumeEntry(path); err != nil {
		return err
	}
	f, err := openResumeFile(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	err = lockFileShared(f)
	switch {
	case errors.Is(err, ErrRepoLocked):
		return nil
	case err != nil:
		return err
	}
	_ = unlockFile(f)
	return ErrControlUnavailable
}
