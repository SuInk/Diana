// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package voiceengine

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("DIANA_TEST_VOICE_WORKER") == "1" {
		runFakeWorkerProcess()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runFakeWorkerProcess() {
	port := "0"
	engine := "cosyvoice"
	for i := 1; i < len(os.Args); i++ {
		switch os.Args[i] {
		case "--port":
			if i+1 < len(os.Args) {
				port = os.Args[i+1]
			}
		case "--engine":
			if i+1 < len(os.Args) {
				engine = os.Args[i+1]
			}
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "engine": engine, "device": "mps", "pid": os.Getpid()})
	})
	mux.HandleFunc("/tts", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if strings.TrimSpace(req.Text) == "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "empty text"})
			return
		}
		wav := buildTestWAV(24000, 1200)
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(wav)
	})
	mux.HandleFunc("/cover", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			OutputAudio string `json:"output_audio"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if err := os.WriteFile(req.OutputAudio, buildTestWAV(44100, 2400), 0o644); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "output_audio": req.OutputAudio, "device": "mps"})
	})
	_ = http.ListenAndServe("127.0.0.1:"+port, mux)
}

func buildTestWAV(sampleRate int, samples int) []byte {
	pcm := make([]byte, samples*2)
	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(36+len(pcm)))
	out.WriteString("WAVEfmt ")
	_ = binary.Write(&out, binary.LittleEndian, uint32(16))
	_ = binary.Write(&out, binary.LittleEndian, uint16(1))
	_ = binary.Write(&out, binary.LittleEndian, uint16(1))
	_ = binary.Write(&out, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&out, binary.LittleEndian, uint32(sampleRate*2))
	_ = binary.Write(&out, binary.LittleEndian, uint16(2))
	_ = binary.Write(&out, binary.LittleEndian, uint16(16))
	out.WriteString("data")
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(pcm)))
	out.Write(pcm)
	return out.Bytes()
}

func TestDownloadFileWithFallbackAndProgress(t *testing.T) {
	payload := bytes.Repeat([]byte("whisper-ggml-weights-chunk-"), 2048)
	var badHits atomic.Int32
	badServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		badHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer badServer.Close()

	goodServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		_, _ = w.Write(payload)
	}))
	defer goodServer.Close()

	dest := filepath.Join(t.TempDir(), "models", "ggml-tiny.bin")
	var maxSeen int64
	err := downloadFileWithFallback(context.Background(), goodServer.Client(), []string{badServer.URL + "/ggml", goodServer.URL + "/ggml"}, dest, int64(len(payload)), func(downloaded, total int64) {
		if downloaded > maxSeen {
			maxSeen = downloaded
		}
		if total != int64(len(payload)) {
			t.Errorf("unexpected total=%d want=%d", total, len(payload))
		}
	})
	if err != nil {
		t.Fatalf("downloadFileWithFallback failed: %v", err)
	}
	if badHits.Load() != 1 {
		t.Fatalf("expected primary failure before mirror fallback, got %d", badHits.Load())
	}
	if maxSeen != int64(len(payload)) {
		t.Fatalf("expected full progress %d, got %d", len(payload), maxSeen)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("downloaded file mismatch: err=%v len=%d", err, len(got))
	}
}

func TestDaemonSupervisorOnDemandWakeAndIdleSleep(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	sup := newDaemonSupervisor("test-cosyvoice", 180*time.Millisecond, func(port int) (daemonLaunchSpec, error) {
		return daemonLaunchSpec{
			Command: exe,
			Args:    []string{"-test.run=^$", "--", "--port", fmt.Sprintf("%d", port), "--engine", "cosyvoice"},
			Env:     append(os.Environ(), "DIANA_TEST_VOICE_WORKER=1"),
			Port:    port,
		}, nil
	})
	defer sup.Close()

	ctx := context.Background()
	ep1, release1, err := sup.Acquire(ctx)
	if err != nil {
		t.Fatalf("first Acquire failed: %v", err)
	}
	snap := sup.Snapshot()
	if !snap.Running || snap.Device != "mps" || snap.ActiveRequests != 1 {
		t.Fatalf("unexpected active snapshot: %+v", snap)
	}

	// 请求未释放期间，超过 idleTimeout 也不能误杀守护进程。
	time.Sleep(240 * time.Millisecond)
	if !sup.Snapshot().Running {
		t.Fatal("daemon slept while an active request was still in flight")
	}
	if sleepErr := sup.Sleep(); sleepErr == nil {
		t.Fatal("expected manual Sleep to refuse while request is in flight")
	}

	release1()

	// 闲置超过 180ms 后应自动退出休眠。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !sup.Snapshot().Running {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if sup.Snapshot().Running {
		t.Fatal("expected daemon to auto-sleep after idle timeout")
	}

	// 下一次请求到来时应自动重新唤醒。
	ep2, release2, err := sup.Acquire(ctx)
	if err != nil {
		t.Fatalf("re-wake Acquire failed: %v", err)
	}
	if ep2 == "" || ep1 == "" {
		t.Fatal("expected valid endpoints across wake cycles")
	}
	release2()
}

func TestManagerVoicesWhisperAndSynthesisIntegration(t *testing.T) {
	root := t.TempDir()
	var readyMu sync.Mutex
	var readyEvents []EngineID
	mgr := NewManager(Options{
		RootDir: root,
		OnEngineReady: func(engine EngineID) {
			readyMu.Lock()
			readyEvents = append(readyEvents, engine)
			readyMu.Unlock()
		},
	})
	defer mgr.Close()

	if len(WhisperTiers()) != 3 {
		t.Fatalf("expected 3 whisper tiers, got %d", len(WhisperTiers()))
	}

	// 测试设置更新与归一化
	updated, err := mgr.UpdateSettings(Settings{
		MirrorMode:         MirrorCN,
		IdleTimeoutMinutes: 6,
		WhisperTier:        "turbo",
	})
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if updated.MirrorMode != MirrorCN || updated.IdleTimeoutMinutes != 6 || updated.WhisperTier != "turbo" {
		t.Fatalf("unexpected settings: %+v", updated)
	}

	// 上传两张角色参考声音卡，验证默认激活与删除自动回退
	wavRaw := buildTestWAV(24000, 24000*4)
	pack1, err := mgr.SaveVoice(context.Background(), "猫娘音", "你好呀主人喵", wavRaw)
	if err != nil {
		t.Fatalf("SaveVoice 1: %v", err)
	}
	pack2, err := mgr.SaveVoice(context.Background(), "御姐音", "", wavRaw)
	if err != nil {
		t.Fatalf("SaveVoice 2: %v", err)
	}
	if mgr.Settings().ActiveVoiceID != pack1.ID {
		t.Fatalf("expected first voice to become active, got %q", mgr.Settings().ActiveVoiceID)
	}
	if err := mgr.DeleteVoice(pack1.ID); err != nil {
		t.Fatalf("DeleteVoice: %v", err)
	}
	if mgr.Settings().ActiveVoiceID != pack2.ID {
		t.Fatalf("expected active voice to fall back to second voice, got %q", mgr.Settings().ActiveVoiceID)
	}

	// 模拟安装 Whisper 并验证路由默认路径自动发现
	mgr.installerHook = func(_ context.Context, m *Manager, engine EngineID, tier string, _ MirrorMode) error {
		switch engine {
		case EngineWhisper:
			spec, _ := whisperTierByID(tier)
			if err := os.MkdirAll(filepath.Dir(m.whisperModelPath(spec.FileName)), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(m.whisperModelPath(spec.FileName), bytes.Repeat([]byte("w"), 4096), 0o644); err != nil {
				return err
			}
			binName := "whisper-cli"
			if runtime.GOOS == "windows" {
				binName = "whisper-cli.exe"
			}
			if err := os.MkdirAll(m.binDir(), 0o755); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(m.binDir(), binName), []byte("stub"), 0o755)
		default:
			return writeJSONFileAtomic(filepath.Join(m.engineDir(engine), ".installed.json"), map[string]any{"ok": true})
		}
	}

	for _, engine := range []EngineID{EngineWhisper, EngineCosyVoice, EngineSeedVC} {
		if err := mgr.StartInstall(engine, ""); err != nil {
			t.Fatalf("StartInstall(%s): %v", engine, err)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		readyMu.Lock()
		doneCount := len(readyEvents)
		readyMu.Unlock()
		if doneCount == 3 && mgr.CosyVoiceInstalled() && mgr.SeedVCInstalled() {
			if _, _, ok := mgr.WhisperRouteDefaults(); ok {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	cmdPath, modelPath, ok := mgr.WhisperRouteDefaults()
	if !ok || cmdPath == "" || !strings.Contains(modelPath, "ggml-large-v3-turbo-q5_0.bin") {
		t.Fatalf("unexpected WhisperRouteDefaults: ok=%v cmd=%q model=%q", ok, cmdPath, modelPath)
	}
	readyMu.Lock()
	gotReady := len(readyEvents)
	readyMu.Unlock()
	if gotReady != 3 {
		t.Fatalf("expected 3 ready callbacks, got %d", gotReady)
	}

	// 将测试守护进程挂入 CosyVoice 与 Seed-VC，验证端到端合成与翻唱调用及卸载
	exe, _ := os.Executable()
	mgr.cosyDaemon = newDaemonSupervisor("CosyVoice 2", time.Minute, func(port int) (daemonLaunchSpec, error) {
		return daemonLaunchSpec{
			Command: exe,
			Args:    []string{"-test.run=^$", "--", "--port", fmt.Sprintf("%d", port), "--engine", "cosyvoice"},
			Env:     append(os.Environ(), "DIANA_TEST_VOICE_WORKER=1"),
			Port:    port,
		}, nil
	})
	mgr.seedVCDaemon = newDaemonSupervisor("Seed-VC", time.Minute, func(port int) (daemonLaunchSpec, error) {
		return daemonLaunchSpec{
			Command: exe,
			Args:    []string{"-test.run=^$", "--", "--port", fmt.Sprintf("%d", port), "--engine", "seedvc"},
			Env:     append(os.Environ(), "DIANA_TEST_VOICE_WORKER=1"),
			Port:    port,
		}, nil
	})

	if err := mgr.Wakeup(context.Background(), EngineCosyVoice); err != nil {
		t.Fatalf("Wakeup CosyVoice: %v", err)
	}
	cosyTest, err := mgr.TestEngine(context.Background(), EngineCosyVoice, "测试本地零样本合成喵", "", nil)
	if err != nil || !cosyTest.OK || cosyTest.AudioBase64 == "" {
		t.Fatalf("TestEngine CosyVoice failed: err=%v res=%+v", err, cosyTest)
	}
	if wav, err := mgr.SynthesizeCosyVoice(context.Background(), "切换引擎后的残留音色", "zh-CN-XiaoyiNeural", "", 1); err != nil || len(wav) == 0 {
		t.Fatalf("SynthesizeCosyVoice with leftover Edge voice: len=%d err=%v", len(wav), err)
	}
	seedTest, err := mgr.TestEngine(context.Background(), EngineSeedVC, "", "", nil)
	if err != nil || !seedTest.OK || seedTest.AudioBase64 == "" {
		t.Fatalf("TestEngine SeedVC failed: err=%v res=%+v", err, seedTest)
	}

	srcSong := filepath.Join(root, "song.wav")
	_ = os.WriteFile(srcSong, buildTestWAV(44100, 44100), 0o644)
	coverPath, err := mgr.ConvertSongCover(context.Background(), srcSong, "", 0)
	if err != nil {
		t.Fatalf("ConvertSongCover failed: %v", err)
	}
	if info, statErr := os.Stat(coverPath); statErr != nil || info.Size() < 44 {
		t.Fatalf("expected non-empty cover file at %s", coverPath)
	}

	snap := mgr.Snapshot()
	if len(snap.Engines) != 3 || len(snap.Voices) != 1 {
		t.Fatalf("unexpected snapshot counts: engines=%d voices=%d", len(snap.Engines), len(snap.Voices))
	}
	if err := mgr.Sleep(EngineCosyVoice); err != nil {
		t.Fatalf("Sleep CosyVoice: %v", err)
	}
	if err := mgr.Uninstall(EngineSeedVC); err != nil {
		t.Fatalf("Uninstall SeedVC: %v", err)
	}
	if mgr.SeedVCInstalled() {
		t.Fatal("SeedVC should not report installed after Uninstall")
	}
}

func TestResolveSpeechVoice(t *testing.T) {
	mgr := NewManager(Options{RootDir: t.TempDir()})
	defer mgr.Close()

	const edgeVoice = "zh-CN-XiaoyiNeural"
	for _, voice := range []string{"", edgeVoice, "御姐音"} {
		if _, _, err := mgr.resolveSpeechVoice(voice); err == nil || !strings.Contains(err.Error(), "尚未上传角色参考音频") {
			t.Fatalf("voice %q without uploads: err=%v", voice, err)
		}
	}

	wavRaw := buildTestWAV(24000, 24000*4)
	save := func(name string) VoicePack {
		t.Helper()
		pack, err := mgr.SaveVoice(context.Background(), name, "", wavRaw)
		if err != nil {
			t.Fatalf("SaveVoice %s: %v", name, err)
		}
		return pack
	}
	active, other := save("猫娘音"), save("御姐音")

	for voice, want := range map[string]string{
		"":                             active.ID,
		other.ID:                       other.ID,
		" 御姐音 ":                        other.ID,
		edgeVoice:                      active.ID,
		"zh-CN-liaoning-XiaobeiNeural": active.ID,
		"en-US-AvaMultilingualNeural":  active.ID,
		"Microsoft Server Speech Text to Speech Voice (zh-CN, XiaoyiNeural)": active.ID,
	} {
		pack, wavPath, err := mgr.resolveSpeechVoice(voice)
		if err != nil || pack.ID != want || wavPath != mgr.voiceWavPath(want) {
			t.Fatalf("voice %q: got %q %q err=%v, want %q", voice, pack.ID, wavPath, err, want)
		}
	}

	for _, voice := range []string{"御姐", "voice_missing", "alloy", "My-Neural"} {
		_, _, err := mgr.resolveSpeechVoice(voice)
		if err == nil || !strings.Contains(err.Error(), "找不到声音卡“"+voice+"”") || strings.Contains(err.Error(), "尚未上传") {
			t.Fatalf("unknown voice %q: err=%v", voice, err)
		}
	}

	// 声音卡恰好起了 Edge 音色的名字时，按名字用这张卡，不回退。
	named := save(edgeVoice)
	if pack, _, err := mgr.resolveSpeechVoice(edgeVoice); err != nil || pack.ID != named.ID {
		t.Fatalf("card named like an Edge voice: got %q err=%v, want %q", pack.ID, err, named.ID)
	}

	if err := os.Remove(mgr.voiceWavPath(active.ID)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.resolveSpeechVoice(""); err == nil || !strings.Contains(err.Error(), "默认声音卡的参考音频文件不存在") {
		t.Fatalf("active card without audio: err=%v", err)
	}
}

func TestSeedVCEmbeddedScripts(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	dir := t.TempDir()
	for name, body := range map[string][]byte{"model_fetch.py": modelFetchScript, "seedvc_worker.py": seedVCWorkerScript} {
		if _, err := writeEmbeddedScript(dir, name, body); err != nil {
			t.Fatal(err)
		}
	}
	script, err := filepath.Abs("seedvc_test.py")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, "-I", "-B", script)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Seed-VC offline checks failed: %v\n%s", err, out)
	}
}
