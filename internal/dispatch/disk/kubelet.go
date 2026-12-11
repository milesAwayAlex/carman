package disk

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"carman/internal/dispatch/kube"
)

// Kubelet reads each node's stats summary from its kubelet, as the
// dispatcher's own account: it lists the nodes through the API server
// (nodes: list) and asks each kubelet at the node's address and port
// (https://ADDRESS:10250/stats/summary), which authorises the account for
// nodes/stats: get. The kubelet's certificate is checked against the
// cluster's CA, as the API server's is. Not through the API server's node
// proxy: that needs nodes/proxy, which lets its holder run commands in any
// pod on the node.
type Kubelet struct {
	Client *kube.Client
	// Holders is how many pods to name by the storage they hold; three
	// when zero.
	Holders int
}

type nodeList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Status struct {
			Addresses []struct {
				Type    string `json:"type"`
				Address string `json:"address"`
			} `json:"addresses"`
			DaemonEndpoints struct {
				KubeletEndpoint struct {
					Port int `json:"Port"`
				} `json:"kubeletEndpoint"`
			} `json:"daemonEndpoints"`
			Capacity    map[string]string `json:"capacity"`
			Allocatable map[string]string `json:"allocatable"`
		} `json:"status"`
	} `json:"items"`
}

// Node is a node as the API server lists it: its name, where its
// kubelet's stats summary is, and what it has (capacity and allocatable,
// as the API writes them: cpu "6", memory "20373484Ki").
type Node struct {
	Name        string
	Summary     string // https://ADDRESS:PORT/stats/summary
	Capacity    map[string]string
	Allocatable map[string]string
}

// Nodes lists the nodes and where each kubelet's summary is; a node with
// no address is in the error, the others are listed.
func (k Kubelet) Nodes(ctx context.Context) ([]Node, error) {
	var nodes nodeList
	if err := k.Client.Do(ctx, http.MethodGet, "/api/v1/nodes", nil, &nodes); err != nil {
		return nil, listError{err}
	}
	if len(nodes.Items) == 0 {
		return nil, listError{errors.New("none")}
	}
	var out []Node
	var errs []error
	for _, n := range nodes.Items {
		addr := ""
		for _, want := range []string{"InternalIP", "ExternalIP", "Hostname"} {
			for _, a := range n.Status.Addresses {
				if a.Type == want && addr == "" {
					addr = a.Address
				}
			}
		}
		port := n.Status.DaemonEndpoints.KubeletEndpoint.Port
		if port == 0 {
			port = 10250
		}
		if addr == "" {
			errs = append(errs, fmt.Errorf("node %s: no address", n.Metadata.Name))
			continue
		}
		out = append(out, Node{Name: n.Metadata.Name, Summary: "https://" + net.JoinHostPort(addr, strconv.Itoa(port)) + "/stats/summary",
			Capacity: n.Status.Capacity, Allocatable: n.Status.Allocatable})
	}
	return out, errors.Join(errs...)
}

// Get reads a kubelet's JSON at url into v, as the dispatcher's account.
func (k Kubelet) Get(ctx context.Context, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if k.Client.Token != nil {
		token, err := k.Client.Token()
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := k.Client.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return &kube.APIError{Code: resp.StatusCode, Message: strings.TrimSpace(string(b))}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(v); err != nil {
		return fmt.Errorf("the kubelet's summary: %w", err)
	}
	return nil
}

type fsStats struct {
	AvailableBytes *uint64 `json:"availableBytes"`
	CapacityBytes  *uint64 `json:"capacityBytes"`
	UsedBytes      *uint64 `json:"usedBytes"`
	InodesFree     *uint64 `json:"inodesFree"`
	Inodes         *uint64 `json:"inodes"`
}

type summary struct {
	Node struct {
		NodeName string   `json:"nodeName"`
		FS       *fsStats `json:"fs"`
		Runtime  *struct {
			ImageFs     *fsStats `json:"imageFs"`
			ContainerFs *fsStats `json:"containerFs"`
		} `json:"runtime"`
	} `json:"node"`
	Pods []struct {
		PodRef struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"podRef"`
		Ephemeral *fsStats `json:"ephemeral-storage"`
	} `json:"pods"`
}

// Read reads every node; the nodes it could not read are named in its error.
func (k Kubelet) Read(ctx context.Context) ([]Reading, error) {
	nodes, err := k.Nodes(ctx)
	if len(nodes) == 0 {
		return nil, err
	}
	var out []Reading
	errs := []error{err}
	for _, n := range nodes {
		r, err := k.node(ctx, n.Name, n.Summary)
		if err != nil {
			errs = append(errs, fmt.Errorf("node %s: %w", n.Name, err))
			if len(r.FS) == 0 {
				continue
			}
			// A summary that lacks a filesystem's figures: what it has
			// still counts, and the node is not read.
		}
		out = append(out, r)
	}
	return out, errors.Join(errs...)
}

func (k Kubelet) node(ctx context.Context, name, url string) (Reading, error) {
	var s summary
	if err := k.Get(ctx, url, &s); err != nil {
		return Reading{}, err
	}
	r := Reading{Node: name}
	// The node's filesystem is the one the kubelet's eviction watches
	// first, and is always there: missing, it is not read. The runtime's
	// are there where they are filesystems of their own; one named without
	// its figures is not read either.
	add := func(fsName string, f *fsStats, always bool) {
		if f == nil && !always {
			return
		}
		if f == nil || f.AvailableBytes == nil || f.CapacityBytes == nil || *f.CapacityBytes == 0 {
			r.Missing = append(r.Missing, fsName)
			return
		}
		fs := FS{Name: fsName, Available: *f.AvailableBytes, Capacity: *f.CapacityBytes}
		// Its inodes, where the kubelet counts them.
		if f.InodesFree != nil && f.Inodes != nil && *f.Inodes > 0 {
			fs.InodesFree, fs.Inodes = *f.InodesFree, *f.Inodes
		}
		r.FS = append(r.FS, fs)
	}
	add("node", s.Node.FS, true)
	if rt := s.Node.Runtime; rt != nil {
		add("image", rt.ImageFs, false)
		add("container", rt.ContainerFs, false)
	}
	var partial error
	if len(r.Missing) > 0 {
		partial = missingError{r.Missing}
	}
	for _, p := range s.Pods {
		if p.Ephemeral != nil && p.Ephemeral.UsedBytes != nil && *p.Ephemeral.UsedBytes > 0 {
			r.Holders = append(r.Holders, Holder{Namespace: p.PodRef.Namespace, Name: p.PodRef.Name, Bytes: *p.Ephemeral.UsedBytes})
		}
	}
	sort.Slice(r.Holders, func(i, j int) bool { return r.Holders[i].Bytes > r.Holders[j].Bytes })
	most := k.Holders
	if most <= 0 {
		most = 3
	}
	r.Holders = r.Holders[:min(len(r.Holders), most)]
	return r, partial
}

// missingError is a summary that names filesystems without their figures.
type missingError struct{ fs []string }

func (e missingError) Error() string {
	return "the kubelet's summary has no free space or size for the filesystem(s): " + strings.Join(e.fs, ", ")
}

// absentError is a summary that does not name the filesystem the hold
// reads (dispatcher.disk.admitOn).
type absentError struct{ fs string }

func (e absentError) Error() string {
	return "the kubelet's summary does not name the filesystem the hold reads: " + e.fs
}

// listError is a failure to list the nodes from the API server.
type listError struct{ err error }

func (e listError) Error() string { return "listing the nodes: " + e.err.Error() }
func (e listError) Unwrap() error { return e.err }

// Why says what kind of failure a reading's error is, in words fit for a
// notice: no address, host or message of the cluster's.
func Why(err error) string {
	var api *kube.APIError
	var unknownCA x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var netErr net.Error
	var opErr *net.OpError
	var list listError
	var missing missingError
	var absent absentError
	if errors.As(err, &list) {
		switch {
		case errors.As(err, &api) && (api.Code == http.StatusForbidden || api.Code == http.StatusUnauthorized):
			return "the dispatcher's account may not list the nodes (nodes: list)"
		case list.err.Error() == "none":
			return "the cluster names no node to read"
		default:
			return "the dispatcher could not list the nodes from the API server"
		}
	}
	switch {
	case errors.As(err, &api) && (api.Code == http.StatusForbidden || api.Code == http.StatusUnauthorized):
		return "a kubelet refused the dispatcher's account (nodes/stats: get, or the kubelet's webhook authorisation)"
	case errors.As(err, &api):
		return fmt.Sprintf("an answer of %d", api.Code)
	case errors.As(err, &unknownCA), errors.As(err, &hostname):
		return "a kubelet's certificate is not one the cluster's CA signed for its address"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "a kubelet did not answer in time"
	case errors.As(err, &opErr):
		return "a kubelet's port could not be reached from the dispatcher's pod"
	case strings.Contains(err.Error(), "no address"):
		return "the cluster names a node with no address"
	case errors.As(err, &absent):
		return fmt.Sprintf("a kubelet's stats summary does not name the %s filesystem, which the hold on new sessions reads (dispatcher.disk.admitOn)", absent.fs)
	case errors.As(err, &missing):
		names := map[string]string{"node": "the kubelet's", "image": "the container images'", "container": "the containers'"}
		var fs []string
		for _, f := range missing.fs {
			fs = append(fs, names[f])
		}
		return "a kubelet's stats summary does not give the free space of " + strings.Join(fs, " and ") + " filesystem"
	default:
		return "a kubelet's answer could not be read"
	}
}
