package pool

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// File descriptors for the lock use a stable inode distinct from the files we
// replace. A crashed process releases the flock when its descriptor closes.
func (s Store) lock() (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(s.dir, ".store.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("run poolctl init first: %w", err)
	}
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err == nil {
		err = s.recoverTransaction()
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (s Store) syncDirectory() error {
	d, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (s Store) replaceFile(name string, data []byte) error {
	f, err := os.CreateTemp(s.dir, ".write-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(f.Name(), filepath.Join(s.dir, name)); err != nil {
		return err
	}
	return s.syncDirectory()
}

// The pair is recoverable even if the machine stops between the two renames.
// All readers and writers replay a pending commit before loading either file.
type storeTransaction struct {
	Config string
	State  string
}

const transactionFile = ".store-transaction.json"

func (s Store) commitPair(cfg, state string) error {
	txn := storeTransaction{Config: cfg, State: state}
	raw, err := json.Marshal(txn)
	if err != nil {
		return err
	}
	if err := s.replaceFile(transactionFile, raw); err != nil {
		return err
	}
	return s.applyTransaction(txn)
}

func (s Store) recoverTransaction() error {
	raw, err := os.ReadFile(filepath.Join(s.dir, transactionFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var txn storeTransaction
	if err := json.Unmarshal(raw, &txn); err != nil || txn.Config == "" || txn.State == "" {
		return errors.New("invalid pending pool store transaction")
	}
	return s.applyTransaction(txn)
}

func (s Store) applyTransaction(txn storeTransaction) error {
	if err := s.replaceFile("config.yaml", []byte(txn.Config)); err != nil {
		return err
	}
	if err := s.replaceFile("state.yaml", []byte(txn.State)); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(s.dir, transactionFile)); err != nil {
		return err
	}
	return s.syncDirectory()
}

// Merge just the records changed since Load. If another action changed the same
// record, preserve that state and require the caller to recheck its preconditions.
func mergeRecords[V comparable](kind string, before, edited, current map[string]V) error {
	keys := slices.Collect(maps.Keys(before))
	for k := range edited {
		if _, exists := before[k]; !exists {
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		old, hadOld := before[k]
		next, hasNext := edited[k]
		if old == next && hadOld == hasNext {
			continue
		}
		live, hasLive := current[k]
		if live == next && hasLive == hasNext {
			continue
		}
		if live != old || hasLive != hadOld {
			return fmt.Errorf("%s %q changed concurrently; reload and retry", kind, k)
		}
		if hasNext {
			current[k] = next
		} else {
			delete(current, k)
		}
	}
	return nil
}
