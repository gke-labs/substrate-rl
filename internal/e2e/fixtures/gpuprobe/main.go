// Copyright 2026 The Agent Substrate Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Command gpuprobe is the actor workload of the GPU e2e suite. It reports what
// an actor sees of the NVIDIA GPU that the worker passes through: the device
// nodes, the driver mount, the environment, and what nvidia-smi says when it
// is run by name.
//
// It holds no GPU state and no open device between requests, so an actor that
// runs it can be suspended at any fidelity.
//
//	GET /healthz -> 200
//	GET /gpu     -> Report as JSON
//
// It writes one report to its log at start, and one per GPUPROBE_LOG_INTERVAL
// when that is set.
//
// The image needs glibc: nvidia-smi comes from the driver mount of the node
// and is dynamically linked. See baseImageOverrides in .ko.yaml.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// listenAddr is where the probe serves: port 80, where the router sends
// requests for an actor.
const listenAddr = ":80"

// logIntervalEnv, when set to a duration, makes the probe write a report to
// its log at that interval, for a reader with no route to the actor.
const logIntervalEnv = "GPUPROBE_LOG_INTERVAL"

// smiQuery is the nvidia-smi query of the probe: one CSV line per GPU.
// smiTimeout bounds one nvidia-smi run. It is less than the timeout of a
// request through the router, so GET /gpu answers with the error.
const smiTimeout = 20 * time.Second

var smiQuery = []string{"--query-gpu=name,driver_version,memory.total", "--format=csv,noheader,nounits"}

// Device is one NVIDIA device node in /dev.
type Device struct {
	Path  string `json:"path"`
	Char  bool   `json:"char"`
	Major uint32 `json:"major"`
	Minor uint32 `json:"minor"`
}

// GPU is one line of the nvidia-smi query.
type GPU struct {
	Name           string `json:"name"`
	DriverVersion  string `json:"driver_version"`
	MemoryTotalMiB string `json:"memory_total_mib"`
}

// SMI is the result of running nvidia-smi by name.
type SMI struct {
	// Path is where PATH resolves nvidia-smi. Empty when it does not.
	Path     string `json:"path"`
	ExitCode int    `json:"exit_code"`
	GPUs     []GPU  `json:"gpus"`
	Output   string `json:"output"`
	Error    string `json:"error,omitempty"`
}

// DriverRoot describes the driver mount, found through LD_LIBRARY_PATH.
type DriverRoot struct {
	// LibDir is the first LD_LIBRARY_PATH entry that holds libnvidia-ml.so.1.
	LibDir string `json:"lib_dir"`
	// Writable is set when the probe could create a file in LibDir.
	Writable bool `json:"writable"`
}

// Report is the body of GET /gpu.
type Report struct {
	// BootID is random per process start. It changes when the actor
	// cold-boots and stays when the actor is restored from memory.
	BootID string `json:"boot_id"`
	// Devices are the entries of /dev whose name starts with "nvidia".
	Devices []Device `json:"devices"`
	// Env holds PATH, LD_LIBRARY_PATH and NVIDIA_VISIBLE_DEVICES, each only
	// when set.
	Env        map[string]string `json:"env"`
	DriverRoot DriverRoot        `json:"driver_root"`
	SMI        SMI               `json:"nvidia_smi"`
}

// listDevicesIn returns each entry of dir, a directory of NVIDIA device nodes.
func listDevicesIn(dir string) []Device {
	entries, _ := os.ReadDir(dir)
	var out []Device
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		out = append(out, statDevice(filepath.Join(dir, e.Name())))
	}
	return out
}

// statDevice returns the device at path.
func statDevice(path string) Device {
	d := Device{Path: path}
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err == nil {
		d.Char = st.Mode&syscall.S_IFMT == syscall.S_IFCHR
		d.Major = unix.Major(uint64(st.Rdev))
		d.Minor = unix.Minor(uint64(st.Rdev))
	}
	return d
}

// listDevices returns the NVIDIA device nodes in dir, and in the directories
// of dir whose name starts with "nvidia", sorted by path.
func listDevices(dir string) []Device {
	entries, _ := os.ReadDir(dir)
	var out []Device
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "nvidia") {
			continue
		}
		// A directory such as /dev/nvidia-caps holds device nodes too.
		if e.IsDir() {
			out = append(out, listDevicesIn(filepath.Join(dir, e.Name()))...)
			continue
		}
		out = append(out, statDevice(filepath.Join(dir, e.Name())))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// parseSMI parses the output of smiQuery: "name, driver, memory" per line.
func parseSMI(out string) ([]GPU, error) {
	var gpus []GPU
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Split(line, ",")
		if len(f) != 3 {
			return nil, fmt.Errorf("nvidia-smi line %q has %d fields, want 3", line, len(f))
		}
		gpus = append(gpus, GPU{
			Name:           strings.TrimSpace(f[0]),
			DriverVersion:  strings.TrimSpace(f[1]),
			MemoryTotalMiB: strings.TrimSpace(f[2]),
		})
	}
	return gpus, nil
}

// runSMI runs nvidia-smi by name, as a user of the actor would.
func runSMI(ctx context.Context) SMI {
	var s SMI
	path, err := exec.LookPath("nvidia-smi")
	if err != nil {
		s.ExitCode = -1
		s.Error = err.Error()
		return s
	}
	s.Path = path
	// Less than the timeout of a request through the router.
	ctx, cancel := context.WithTimeout(ctx, smiTimeout)
	defer cancel()
	// Standard output only: a warning on standard error is not a CSV line.
	out, err := exec.CommandContext(ctx, "nvidia-smi", smiQuery...).Output()
	s.Output = strings.TrimSpace(string(out))
	if err != nil {
		s.ExitCode = -1
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			s.ExitCode = exit.ExitCode()
		}
		s.Error = err.Error()
		return s
	}
	if s.GPUs, err = parseSMI(s.Output); err != nil {
		s.Error = err.Error()
	}
	return s
}

// driverRoot finds the driver libraries through libraryPath, the value of
// LD_LIBRARY_PATH.
func driverRoot(libraryPath string) DriverRoot {
	var d DriverRoot
	for _, dir := range filepath.SplitList(libraryPath) {
		if _, err := os.Stat(filepath.Join(dir, "libnvidia-ml.so.1")); err != nil {
			continue
		}
		d.LibDir = dir
		probe := filepath.Join(dir, ".gpuprobe-write-test")
		if err := os.WriteFile(probe, nil, 0o600); err == nil {
			d.Writable = true
			_ = os.Remove(probe)
		}
		break
	}
	return d
}

func newReport(ctx context.Context, bootID string) Report {
	r := Report{BootID: bootID, Devices: listDevices("/dev"), Env: map[string]string{}}
	for _, k := range []string{"PATH", "LD_LIBRARY_PATH", "NVIDIA_VISIBLE_DEVICES"} {
		if v, ok := os.LookupEnv(k); ok {
			r.Env[k] = v
		}
	}
	r.DriverRoot = driverRoot(os.Getenv("LD_LIBRARY_PATH"))
	r.SMI = runSMI(ctx)
	return r
}

func main() {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		log.Fatalf("boot id: %v", err)
	}
	bootID := hex.EncodeToString(b)

	logReport := func(event string) {
		if b, err := json.Marshal(newReport(context.Background(), bootID)); err == nil {
			log.Printf("gpuprobe %s %s", event, b)
		}
	}
	// In the background: the first nvidia-smi on a GPU can be slow, and the
	// wakeup probe needs the server.
	go logReport("start")
	if v := os.Getenv(logIntervalEnv); v != "" {
		interval, err := time.ParseDuration(v)
		if err != nil || interval <= 0 {
			log.Fatalf("%s=%q is not a positive duration", logIntervalEnv, v)
		}
		go func() {
			for range time.Tick(interval) {
				logReport("tick")
			}
		}()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /gpu", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(newReport(req.Context(), bootID)); err != nil {
			log.Printf("write /gpu: %v", err)
		}
	})
	srv := &http.Server{Addr: listenAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
