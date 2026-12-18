package voice

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/anchor-inference/daedalus-cli/internal/fetch"
)

// The engine is sherpa-onnx, as its authors build it, and is run as a program of its own: to link it
// would need a C compiler for every system dae is built for. The version is pinned with the digests
// GitHub gives for the files, which were compared with the files themselves.
//
// Two of its programs are used: sherpa-onnx-offline for the models that want to see a whole phrase,
// sherpa-onnx for those made for a stream. Each loads the model, reads one recording, writes the words
// and ends. Its servers would keep the model loaded and answer sooner, 0.2 and 0.6 seconds instead of
// 1.2 and 2.8 for a phrase of eight, but they listen on every network address of the machine and
// cannot be told not to. The programs with a microphone show no level, and their words only on a
// terminal.
const (
	engineVersion = "2.0.4"
	engineFrom    = "https://github.com/k2-fsa/sherpa-onnx/releases/download/v" + engineVersion + "/sherpa-onnx-v" + engineVersion + "-"
	modelsFrom    = "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/"
)

// engines are the archives by system, without the part that speaks where there is such a build. Those
// for Windows carry the C runtime in them, so that nothing else has to be installed.
var engines = map[string]fetch.File{
	"linux/amd64":   {URL: engineFrom + "linux-x64-shared-no-tts.tar.bz2", Size: 41877951, SHA256: "cfcec5d93bf52bd3d4653fe766a6cf6018ca2986563a4245617b9353c1eb1327"},
	"linux/arm64":   {URL: engineFrom + "linux-aarch64-shared-cpu.tar.bz2", Size: 43867763, SHA256: "e17a7c8a8871863f7d6ea5521d33b1ac9700dbf5ee131772834fbe17a1eced4e"},
	"darwin/amd64":  {URL: engineFrom + "osx-x64-shared-no-tts.tar.bz2", Size: 33829674, SHA256: "d91a4de138514c454adc7f5c684358e1a8d32b6478ea0ac53529b3ff0e72598c"},
	"darwin/arm64":  {URL: engineFrom + "osx-arm64-shared-no-tts.tar.bz2", Size: 30081908, SHA256: "3cc8adbcccd438e6246c830ad27dff1bae7606fe83353a0af513b4c920dda824"},
	"windows/amd64": {URL: engineFrom + "win-x64-shared-MT-Release-no-tts.tar.bz2", Size: 32427158, SHA256: "156c0bc9d11c2e487988af145b1884e52b407930e4fbe5f0ff16fb65c7a639a8"},
	"windows/arm64": {URL: engineFrom + "win-arm64-shared-MT-Release-no-tts.tar.bz2", Size: 30531720, SHA256: "ccf41308d53f7ffea7b17a8c41d8e0022b81be7500f80ed53b5bc01659414912"},
}

// engineHere is the archive for this machine, or why there is none.
func engineHere() (fetch.File, error) {
	file, ok := engines[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return file, fmt.Errorf("there is no speech engine for %s on %s", runtime.GOOS, runtime.GOARCH)
	}
	if runtime.GOOS == "linux" {
		// dae runs on any Linux, its engine only beside the C library it was built with.
		loader := map[string]string{"amd64": "/lib64/ld-linux-x86-64.so.2", "arm64": "/lib/ld-linux-aarch64.so.1"}[runtime.GOARCH]
		if _, err := os.Stat(loader); err != nil {
			return file, errors.New("the speech engine needs glibc, which this Linux does not have")
		}
	}
	return file, nil
}

// model is one a person can choose.
type model struct {
	id, label string
	file      fetch.File
	// about is what tells it from the others, in a few words.
	about string
	// speaks names its languages, memory what it takes while it recognises.
	speaks, memory string
	licence        string
	// stream is one made for a stream, which the other program of the engine runs. It alone can be told
	// the language; the others hear it themselves and have no way to be told.
	stream bool
}

const europe = "English, Russian, German, French, Spanish, Italian, Portuguese, Polish, Ukrainian, Dutch and 15 more languages of Europe"

// models is a short list on purpose: the first is the standard one.
var models = []model{
	{id: "parakeet-redux", label: "Parakeet Redux", about: "25 languages, a good beginning", speaks: europe, memory: "0.9 GB", licence: "CC-BY-4.0, by Moondream after NVIDIA",
		file: fetch.File{URL: modelsFrom + "sherpa-onnx-nemo-parakeet-tdt-0.6b-redux-int8.tar.bz2", Size: 327703955, SHA256: "6f76c0ff70de59cc4f23fa046a7449e6d7448ac6473496e923b2a65afe4dba32"}},
	{id: "parakeet-ultra", label: "Parakeet Ultra", about: "25 languages, hears best", speaks: europe, memory: "0.9 GB", licence: "CC-BY-4.0, by Moondream after NVIDIA",
		file: fetch.File{URL: modelsFrom + "sherpa-onnx-nemo-parakeet-tdt-0.6b-ultra-int8.tar.bz2", Size: 487134290, SHA256: "d216b71d7f628b3f2f2a20ee7ead39ff0b075984959eb4bf6ddf8dc8da737c09"}},
	{id: "fast-conformer", label: "Fast Conformer", about: "10 languages, the quickest", memory: "0.3 GB", licence: "CC-BY-4.0, by NVIDIA",
		speaks: "English, Russian, German, French, Spanish, Italian, Polish, Ukrainian, Belarusian and Croatian. It mishears more, and leaves out commas and full stops in short phrases",
		file:   fetch.File{URL: modelsFrom + "sherpa-onnx-nemo-fast-conformer-transducer-be-de-en-es-fr-hr-it-pl-ru-uk-20k-int8.tar.bz2", Size: 106546673, SHA256: "06072bad277f0f4c29cc866d7c62b0e47936da39afafeae453faa925025ccad6"}},
	{id: "nemotron", label: "Nemotron 3.5", about: "28 languages, Asian ones too", stream: true, memory: "1 GB", licence: "OpenMDW-1.1, by NVIDIA",
		speaks: "English, Russian, Chinese, Japanese, Korean, Hindi, Arabic, Turkish, Vietnamese and 19 languages of Europe. It is the slowest",
		file:   fetch.File{URL: modelsFrom + "sherpa-onnx-nemotron-3.5-asr-streaming-0.6b-560ms-int8-2026-06-11.tar.bz2", Size: 475271763, SHA256: "c6bf5e0df765f9d5b43bc9e0536d4b4b3e7d40bdf5ecf13e45f134c51c05ae3a"}},
}

func modelOf(id string) (model, bool) {
	for _, m := range models {
		if m.id == id {
			return m, true
		}
	}
	return models[0], false
}

// languages are those Nemotron can be told, by how many people speak them, with the names its file has
// for them. One it does not know it takes for "automatic" without a word.
var languages = []struct{ code, name string }{
	{"en", "English"}, {"zh-CN", "Chinese"}, {"hi", "Hindi"}, {"es", "Spanish"}, {"ar", "Arabic"}, {"fr", "French"},
	{"pt-BR", "Portuguese"}, {"ru", "Russian"}, {"de", "German"}, {"ja-JP", "Japanese"}, {"tr", "Turkish"}, {"vi-VN", "Vietnamese"},
	{"ko", "Korean"}, {"it", "Italian"}, {"pl", "Polish"}, {"uk", "Ukrainian"}, {"nl", "Dutch"}, {"ro", "Romanian"},
	{"hu", "Hungarian"}, {"cs", "Czech"}, {"sv", "Swedish"}, {"bg", "Bulgarian"}, {"da", "Danish"}, {"fi", "Finnish"},
	{"sk", "Slovak"}, {"nb", "Norwegian"}, {"hr", "Croatian"}, {"et", "Estonian"},
}

// part finds a file of a model below its folder: the archives have one folder of their own on top, and
// what is quantised has .int8 in its name.
func part(dir, name string) (string, error) {
	for _, pattern := range []string{name + ".int8.onnx", name + ".onnx", name} {
		if found, _ := filepath.Glob(filepath.Join(dir, "*", pattern)); len(found) > 0 {
			return found[0], nil
		}
	}
	return "", fmt.Errorf("the model in %s has no %s", dir, name)
}
