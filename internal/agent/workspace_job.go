package agent

import (
	"encoding/base64"
	"strings"
	"time"
)

const workspaceNamespace = "myprod-compute"
const workspaceQuery = "?namespace=" + workspaceNamespace

type fields = map[string]any

// workspaceJob accepts only an enrolled slot and the command data. Both job
// types run in the compute namespace, with no application or operator secrets.
func workspaceJob(id, workspaceID string, slot computeSlot, image, script string, scrub bool) fields {
	operation := "run"
	if scrub {
		operation = "scrub"
	}
	return workspaceOperationJob(id, workspaceID, slot, image, script, operation)
}

func workspaceOperationJob(id, workspaceID string, slot computeSlot, image, script, operation string) fields {
	args := []string{"run", slot.Volume, workspaceID, base64.StdEncoding.EncodeToString([]byte(script)), id}
	caps := []string{"chown", "sys_chroot", "setuid", "setgid", "kill"}
	if operation == "fence" {
		args = []string{"fence", slot.Volume, workspaceID, script}
		caps = nil
	}
	if operation == "scrub" {
		args = []string{"scrub", slot.Volume, workspaceID}
		caps = []string{"dac_override", "fowner"}
	}
	driver := fields{
		"image":           image,
		"entrypoint":      []string{"/usr/local/bin/workspace-launch"},
		"args":            args,
		"network_mode":    "none",
		"readonly_rootfs": true,
		"cap_drop":        []string{"ALL"},
		"cap_add":         caps,
		"security_opt":    []string{"no-new-privileges"},
		"cpu_hard_limit":  true,
		"pids_limit":      128,
		// Nomad encodes nested Docker driver blocks as lists of maps.
		"logging": []fields{{"type": "json-file", "config": []fields{{"max-file": "2", "max-size": "1m"}}}},
	}
	if operation == "run" {
		devices := []fields{}
		for _, name := range []string{"null", "zero", "urandom"} {
			devices = append(devices, fields{"host_path": "/dev/" + name, "container_path": "/runtime/dev/" + name, "cgroup_permissions": "rw"})
		}
		driver["devices"] = devices
	}
	task := fields{
		"Name":         "compute",
		"Driver":       "docker",
		"KillSignal":   "SIGTERM",
		"User":         "0", // the trusted launcher drops to nobody before invoking the command
		"Config":       driver,
		"Resources":    fields{"CPU": slot.CPU, "MemoryMB": slot.MemoryMB},
		"LogConfig":    fields{"MaxFiles": 2, "MaxFileSizeMB": 1},
		"VolumeMounts": []fields{{"Volume": "data", "Destination": "/runtime/workspace"}},
	}
	group := fields{
		"Name":             "workspace",
		"Count":            1,
		"Tasks":            []fields{task},
		"RestartPolicy":    fields{"Attempts": 0, "Mode": "fail"},
		"ReschedulePolicy": fields{"Attempts": 0, "Unlimited": false},
		"Volumes":          fields{"data": fields{"Name": "data", "Type": "host", "Source": slot.Volume}},
	}
	if slot.Architecture == "amd64" {
		group["Disconnect"] = fields{"LostAfter": int64(24 * time.Hour), "Replace": false, "Reconcile": "keep_original"}
	}
	job := fields{
		"ID":          id,
		"Name":        id,
		"Namespace":   workspaceNamespace,
		"Type":        "batch",
		"Priority":    1,
		"Datacenters": []string{slot.datacenter()},
		"Constraints": []fields{
			{"LTarget": "${node.unique.name}", "Operand": "=", "RTarget": slot.Node},
			{"LTarget": "${attr.kernel.name}", "Operand": "=", "RTarget": "linux"},
			{"LTarget": "${attr.cpu.arch}", "Operand": "=", "RTarget": computeArch(slot.Architecture)},
		},
		"TaskGroups": []fields{group},
	}
	return fields{"Job": job, "EnforceIndex": true, "JobModifyIndex": 0}
}

func jobPath(id string) string             { return "/v1/job/" + id }
func terminalAllocation(state string) bool { return state == "complete" || state == "failed" }
func isWorkspaceToken(token string) bool   { return strings.HasPrefix(token, "ws1_") }
