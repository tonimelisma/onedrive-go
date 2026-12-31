package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	synccontrol "github.com/tonimelisma/onedrive-go/internal/synccontrol"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/perf"
)

// Validates: R-6.6.16
func TestMainWithWriters_PerfCaptureJSON_ForOneShotOwner(t *testing.T) {
	setTestDriveHome(t)

	var captured synccontrol.PerfCaptureRequest
	expectedOutputDir := filepath.Join(t.TempDir(), "capture-bundle")

	startCLIControlSocket(t, synccontrol.StatusResponse{OwnerMode: synccontrol.OwnerModeOneShot}, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == synccontrol.PathPerfCapture:
			if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if err := json.NewEncoder(w).Encode(synccontrol.PerfCaptureResponse{
				OwnerMode: synccontrol.OwnerModeOneShot,
				Result: perf.CaptureResult{
					OutputDir:     expectedOutputDir,
					ManifestPath:  filepath.Join(expectedOutputDir, "manifest.json"),
					CPUProfile:    filepath.Join(expectedOutputDir, "cpu.pprof"),
					HeapProfile:   filepath.Join(expectedOutputDir, "heap.pprof"),
					BlockProfile:  filepath.Join(expectedOutputDir, "block.pprof"),
					MutexProfile:  filepath.Join(expectedOutputDir, "mutex.pprof"),
					GoroutineDump: filepath.Join(expectedOutputDir, "goroutine.txt"),
					TracePath:     filepath.Join(expectedOutputDir, "trace.out"),
				},
			}); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
		default:
			http.Error(w, "unexpected request", http.StatusNotFound)
		}
	})

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	exitCode := mainWithWriters([]string{
		"--json",
		"perf",
		"capture",
		"--duration=5s",
		"--output", expectedOutputDir,
		"--trace",
		"--full-detail",
	}, &stdout, &stderr)
	require.Zero(t, exitCode)
	assert.Empty(t, stderr.String())

	assert.Equal(t, int64(5000), captured.DurationMS)
	assert.Equal(t, expectedOutputDir, captured.OutputDir)
	assert.True(t, captured.Trace)
	assert.True(t, captured.FullDetail)

	var decoded synccontrol.PerfCaptureResponse
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &decoded))
	assert.Equal(t, synccontrol.OwnerModeOneShot, decoded.OwnerMode)
	assert.Equal(t, expectedOutputDir, decoded.Result.OutputDir)
	assert.NotEmpty(t, decoded.Result.TracePath)
}

// How long a capture may last is the running sync's to say, since the capture
// holds its profilers: the command sends what was asked and shows the answer.
//
// Validates: R-6.6.16, R-2.9.7
func TestMainWithWriters_PerfCaptureDurationIsTheOwnersToJudge(t *testing.T) {
	setTestDriveHome(t)

	var asked []int64
	startCLIControlSocket(t, synccontrol.StatusResponse{OwnerMode: synccontrol.OwnerModeWatch}, func(w http.ResponseWriter, r *http.Request) {
		var request synccontrol.PerfCaptureRequest
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		asked = append(asked, request.DurationMS)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		assert.NoError(t, json.NewEncoder(w).Encode(synccontrol.MutationResponse{
			Status: synccontrol.StatusError, Code: synccontrol.ErrorInvalidRequest, Message: "the owner's limit",
		}))
	})

	for _, duration := range []string{"1s", "2m", "1h"} {
		var stdout, stderr bytes.Buffer
		assert.Equal(t, 1, mainWithWriters([]string{"perf", "capture", "--duration=" + duration}, &stdout, &stderr))
		assert.Empty(t, stdout.String())
		assert.Contains(t, stderr.String(), "the owner's limit")
	}
	assert.Equal(t, []int64{1000, 120_000, 3_600_000}, asked)
}

// Validates: R-6.6.16
func TestMainWithWriters_PerfCaptureFailsWhenNoOwnerIsRunning(t *testing.T) {
	setTestDriveHome(t)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	exitCode := mainWithWriters([]string{
		"perf",
		"capture",
		"--duration=5s",
	}, &stdout, &stderr)

	assert.Equal(t, 1, exitCode)
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "no active sync owner")
}
