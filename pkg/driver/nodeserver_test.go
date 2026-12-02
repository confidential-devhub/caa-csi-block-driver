// (C) Copyright Confidential Containers Contributors
// SPDX-License-Identifier: Apache-2.0

package driver

import (
	b64 "encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
)

func TestParseKataVolumeStats(t *testing.T) {
	t.Parallel()

	valid := []byte(`{
		"usage": [
			{"available": 100, "total": 200, "used": 100, "unit": 1},
			{"available": 50, "total": 100, "used": 50, "unit": 2}
		],
		"volume_condition": {"abnormal": false, "message": "OK"}
	}`)

	resp, err := parseKataVolumeStats(valid)
	if err != nil {
		t.Fatalf("expected valid kata stats JSON to parse, got: %v", err)
	}
	if len(resp.Usage) != 2 {
		t.Fatalf("expected 2 usage entries, got %d", len(resp.Usage))
	}
	if resp.Usage[0].Unit != csi.VolumeUsage_BYTES || resp.Usage[0].Total != 200 || resp.Usage[0].Used != 100 {
		t.Fatalf("unexpected bytes usage: %+v", resp.Usage[0])
	}
	if resp.Usage[1].Unit != csi.VolumeUsage_INODES || resp.Usage[1].Total != 100 || resp.Usage[1].Available != 50 {
		t.Fatalf("unexpected inode usage: %+v", resp.Usage[1])
	}

	// Old incorrect flat schema must not silently succeed with zeros.
	flat := []byte(`{"usedBytes":10,"totalBytes":20,"availBytes":10,"usedInodes":1,"totalInodes":2,"freeInodes":1}`)
	if _, err := parseKataVolumeStats(flat); err == nil {
		t.Fatal("expected flat usedBytes schema to be rejected")
	}

	if _, err := parseKataVolumeStats([]byte(`{"usage":[]}`)); err == nil {
		t.Fatal("expected empty usage array to be rejected")
	}

	if _, err := parseKataVolumeStats([]byte(`not-json`)); err == nil {
		t.Fatal("expected invalid JSON to be rejected")
	}
}

func TestNodePublishVolume(t *testing.T) {
	publish := func(t *testing.T, mount *csi.VolumeCapability_MountVolume, volumeContext map[string]string) mountInfoJSON {
		t.Helper()
		rootDir := t.TempDir()
		t.Setenv("KATA_DIRECT_VOLUME_ROOT_PATH", rootDir)
		targetPath := filepath.Join(t.TempDir(), "pods", "uid", "volumes", "kubernetes.io~csi", "pvc", "mount")

		ns := &nodeServer{devices: map[string]string{"vol-1": "vol-0123456789abcdef0"}}
		_, err := ns.NodePublishVolume(t.Context(), &csi.NodePublishVolumeRequest{
			VolumeId:   "vol-1",
			TargetPath: targetPath,
			VolumeCapability: &csi.VolumeCapability{
				AccessType: &csi.VolumeCapability_Mount{Mount: mount},
			},
			VolumeContext: volumeContext,
		})
		if err != nil {
			t.Fatalf("NodePublishVolume() error = %v", err)
		}

		data, err := os.ReadFile(filepath.Join(rootDir, b64.URLEncoding.EncodeToString([]byte(targetPath)), mountInfoFileName))
		if err != nil {
			t.Fatal(err)
		}
		var info mountInfoJSON
		if err := json.Unmarshal(data, &info); err != nil {
			t.Fatal(err)
		}
		return info
	}

	t.Run("records the pod fsGroup for the pod VM", func(t *testing.T) {
		info := publish(t, &csi.VolumeCapability_MountVolume{FsType: "ext4", VolumeMountGroup: "2000"}, nil)
		if got := info.Metadata["fsGroup"]; got != "2000" {
			t.Fatalf("metadata fsGroup = %q, want %q", got, "2000")
		}
	})

	t.Run("drops a StorageClass fsGroup when the pod sets none", func(t *testing.T) {
		info := publish(t, &csi.VolumeCapability_MountVolume{FsType: "ext4"}, map[string]string{"fsGroup": "3000"})
		if got, ok := info.Metadata["fsGroup"]; ok {
			t.Fatalf("metadata fsGroup = %q, want it unset", got)
		}
	})
}

func TestNodeGetCapabilities(t *testing.T) {
	resp, err := (&nodeServer{}).NodeGetCapabilities(t.Context(), &csi.NodeGetCapabilitiesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range resp.GetCapabilities() {
		if c.GetRpc().GetType() == csi.NodeServiceCapability_RPC_VOLUME_MOUNT_GROUP {
			return
		}
	}
	t.Fatal("VOLUME_MOUNT_GROUP not advertised, so kubelet will not pass the pod fsGroup")
}

func TestRequestedFsType(t *testing.T) {
	tests := []struct {
		name       string
		capability *csi.VolumeCapability
		context    map[string]string
		want       string
	}{
		{
			name: "mount capability takes precedence",
			capability: &csi.VolumeCapability{
				AccessType: &csi.VolumeCapability_Mount{
					Mount: &csi.VolumeCapability_MountVolume{FsType: "xfs"},
				},
			},
			context: map[string]string{"csi.storage.k8s.io/fstype": "ext4"},
			want:    "xfs",
		},
		{
			name:    "volume context fallback",
			context: map[string]string{"csi.storage.k8s.io/fstype": "xfs"},
			want:    "xfs",
		},
		{
			name: "default",
			want: "ext4",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := requestedFsType(tt.capability, tt.context); got != tt.want {
				t.Fatalf("requestedFsType() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRequestedFsTypeByProvider(t *testing.T) {
	mount := func(fsType string) *csi.VolumeCapability {
		return &csi.VolumeCapability{
			AccessType: &csi.VolumeCapability_Mount{
				Mount: &csi.VolumeCapability_MountVolume{FsType: fsType},
			},
		}
	}
	for _, tc := range []struct{ provider, requested, want string }{
		{"ibmcloud", "xfs", "xfs"},
		{"aws", "xfs", "xfs"},
		// Anything other than xfs is recorded as ext4, as before xfs support.
		{"ibmcloud", "", "ext4"},
		{"ibmcloud", "ext4", "ext4"},
		{"aws", "ext3", "ext4"},
		// libvirt disks are formatted as ext4 on the host, whatever was requested.
		{"libvirt", "xfs", "ext4"},
	} {
		got := requestedFsType(mount(tc.requested), map[string]string{"cloudProvider": tc.provider})
		if got != tc.want {
			t.Errorf("%s requesting %q: got %q, want %q", tc.provider, tc.requested, got, tc.want)
		}
	}
}

// writeMountInfoDir creates a base64-encoded dir under rootDir with a
// mountInfo.json inside it. Returns the dir path.
func writeMountInfoDir(t *testing.T, rootDir, targetPath string, info *mountInfoJSON) string {
	t.Helper()
	dirName := b64.URLEncoding.EncodeToString([]byte(targetPath))
	dirPath := filepath.Join(rootDir, dirName)
	if err := os.MkdirAll(dirPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if info != nil {
		data, err := json.Marshal(info)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dirPath, mountInfoFileName), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dirPath
}

func TestCleanStaleMountInfoDirs_TargetExists(t *testing.T) {
	t.Parallel()

	rootDir := t.TempDir()
	targetPath := t.TempDir()

	dirPath := writeMountInfoDir(t, rootDir, targetPath, &mountInfoJSON{
		VolumeType: "directvol",
		Device:     "/dev/sda",
		FsType:     "ext4",
	})

	cleanStaleMountInfoDirs(rootDir)

	if _, err := os.Stat(dirPath); err != nil {
		t.Fatal("dir should NOT be removed when target path exists")
	}
}

func TestCleanStaleMountInfoDirs_TargetGone(t *testing.T) {
	t.Parallel()

	rootDir := t.TempDir()
	targetPath := filepath.Join(t.TempDir(), "gone")

	dirPath := writeMountInfoDir(t, rootDir, targetPath, &mountInfoJSON{
		VolumeType: "directvol",
		Device:     "/dev/sda",
		FsType:     "ext4",
	})

	cleanStaleMountInfoDirs(rootDir)

	if _, err := os.Stat(dirPath); !os.IsNotExist(err) {
		t.Fatal("dir should be removed when target path is gone")
	}
}

func TestCleanStaleMountInfoDirs_CorruptJSON(t *testing.T) {
	t.Parallel()

	rootDir := t.TempDir()
	targetPath := "/tmp/corrupt-" + t.Name()
	dirName := b64.URLEncoding.EncodeToString([]byte(targetPath))
	dirPath := filepath.Join(rootDir, dirName)
	if err := os.MkdirAll(dirPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirPath, mountInfoFileName), []byte("not valid json{{{"), 0o644); err != nil {
		t.Fatal(err)
	}

	cleanStaleMountInfoDirs(rootDir)

	if _, err := os.Stat(dirPath); !os.IsNotExist(err) {
		t.Fatal("dir with corrupt mountInfo.json should be removed")
	}
}

func TestCleanStaleMountInfoDirs_NoMountInfoFile(t *testing.T) {
	t.Parallel()

	rootDir := t.TempDir()
	targetPath := "/tmp/no-file-" + t.Name()

	dirPath := writeMountInfoDir(t, rootDir, targetPath, nil)

	cleanStaleMountInfoDirs(rootDir)

	if _, err := os.Stat(dirPath); err != nil {
		t.Fatal("dir without mountInfo.json should be left alone")
	}
}

func TestCleanStaleMountInfoDirs_EmptyRoot(t *testing.T) {
	t.Parallel()

	cleanStaleMountInfoDirs(t.TempDir())
}

func TestCleanStaleMountInfoDirs_NonexistentRoot(t *testing.T) {
	t.Parallel()

	cleanStaleMountInfoDirs("/nonexistent/path/" + t.Name())
}
