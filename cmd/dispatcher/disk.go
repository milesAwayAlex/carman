package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"carman/internal/cachetrim"
	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/kube"
)

// diskWatch is the watch of the nodes' free disk space (ADR
// new-disk-guard): lines as DISPATCHER_DISK_BELOW names them (25Gi,15Gi),
// read every DISPATCHER_DISK_EVERY (5m) from the kubelets, as the
// dispatcher's account.
func diskWatch(below, every string, log disk.Log, client *kube.Client, logger *slog.Logger) (*disk.Watch, error) {
	lines, err := disk.ParseLines(below, cachetrim.ParseSize)
	if err != nil {
		return nil, fmt.Errorf("DISPATCHER_DISK_BELOW: %w", err)
	}
	w := &disk.Watch{Log: log, Below: lines, Logger: logger}
	if every != "" {
		if w.Every, err = time.ParseDuration(every); err != nil || w.Every <= 0 {
			return nil, fmt.Errorf("DISPATCHER_DISK_EVERY: %q is not a duration", every)
		}
	}
	if client == nil {
		// Out of a cluster there is nothing to read: told as unread.
		w.Reader = noNodes{}
	} else {
		w.Reader = disk.Kubelet{Client: client}
	}
	return w, nil
}

type noNodes struct{}

func (noNodes) Read(context.Context) ([]disk.Reading, error) {
	return nil, errors.New("this dispatcher is not in a cluster")
}
