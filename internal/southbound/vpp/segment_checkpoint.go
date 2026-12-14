package vpp

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
)

// VPP rejects duplicate binding SIDs and has no SR-MPLS policy dump API.
// Adopt only an exact persisted configuration on the same running process.
type segmentCheckpoint struct {
	Process  string
	Segments *config.SegmentRoutingConfig
}

func (p *VPPPlugin) EnableSegmentCheckpoints(path string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.segmentPath = path
}

func segmentProcess(pid uint32) (string, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	// The parenthesized process name may itself contain spaces or ')'.
	stat := string(raw)
	end := strings.LastIndexByte(stat, ')')
	fields := strings.Fields(stat[end+1:])
	if end < 0 || len(fields) < 20 {
		return "", fmt.Errorf("invalid process stat for VPP %d", pid)
	}
	return fmt.Sprintf("%s:%d:%s", strings.TrimSpace(string(boot)), pid, fields[19]), nil
}

func (p *VPPPlugin) saveSegments(cfg *model.RouterConfig) error {
	id, err := segmentProcess(p.vppPID)
	if err != nil {
		return fmt.Errorf("identify VPP for segment checkpoint: %w", err)
	}
	return saveCheckpoint(p.segmentPath, segmentCheckpoint{Process: id, Segments: segmentConfig(cfg)})
}

func (p *VPPPlugin) resumeSegments(diff *engine.ConfigDiff) bool {
	if !p.resumeEVPN || p.segmentPath == "" || p.vppPID == 0 || !reflect.DeepEqual(segmentConfig(diff.OldConfig), &config.SegmentRoutingConfig{}) {
		return false
	}
	data, err := os.ReadFile(p.segmentPath)
	if err != nil {
		return false
	}
	var saved segmentCheckpoint
	if json.Unmarshal(data, &saved) != nil || !reflect.DeepEqual(saved.Segments, segmentConfig(diff.NewConfig)) {
		return false
	}
	id, err := segmentProcess(p.vppPID)
	return err == nil && id == saved.Process
}
