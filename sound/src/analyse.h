// Per-clip features: Essentia (mel input, tempo, key, loudness) and ONNX Runtime
// (effnet-discogs and its heads), the way the Python trial computed them
// (changes/sound-analysis.md, "What is computed").
#pragma once

#include <filesystem>
#include <memory>
#include <optional>
#include <span>
#include <string>
#include <vector>

#include <nlohmann/json.hpp>

namespace sxsw {

struct ClipFeatures {
  int patches = 0;
  double seconds = 0;
  std::vector<float> styles;     // 400, mean over patches of effnet "activations"
  std::vector<float> embedding;  // 1280, mean over patches of effnet "embeddings"
  double danceability = 0, voice = 0, approachability = 0, engagement = 0;
  std::vector<float> moods;        // 56
  std::vector<float> instruments;  // 40
  double bpm = 0, bpmConf = 0;
  std::string key, scale;
  double keyStrength = 0;
  double lufs = 0, lra = 0;
};

// The class names of the models, from their JSON metadata.
struct Classes {
  std::vector<std::string> styles, moods, instruments;
};

// Models names the effnet and heads files (without .onnx/.json) inside a models
// directory, and builds the model_set string.
struct ModelFiles {
  static constexpr const char* effnet = "discogs-effnet-bsdynamic-1";
  static constexpr const char* danceability = "danceability-discogs-effnet-1";
  static constexpr const char* voice = "voice_instrumental-discogs-effnet-1";
  static constexpr const char* approachability = "approachability_2c-discogs-effnet-1";
  static constexpr const char* engagement = "engagement_2c-discogs-effnet-1";
  static constexpr const char* moods = "mtg_jamendo_moodtheme-discogs-effnet-1";
  static constexpr const char* instruments = "mtg_jamendo_instrument-discogs-effnet-1";
};

// model_set: names the models and the Essentia build; results of different model
// sets are never compared (the server refuses to mix them in a year).
std::string modelSet();

// Analyser loads the models once (single-threaded ONNX sessions) and analyses clips.
// Not thread-safe; one per process.
class Analyser {
 public:
  explicit Analyser(const std::filesystem::path& modelsDir);
  ~Analyser();
  Analyser(const Analyser&) = delete;
  Analyser& operator=(const Analyser&) = delete;

  // analyse decodes the file at path with Essentia's MonoLoader (16 kHz and
  // 44.1 kHz). The path may be /proc/self/fd/N of a memfd (audio never on disk).
  // nullopt when the clip is too short for one 128-frame patch.
  std::optional<ClipFeatures> analyse(const std::string& path);

  const Classes& classes() const;

 private:
  struct Impl;
  std::unique_ptr<Impl> impl_;
};

// The trial's clips.jsonl fields for one clip (`sxsw-sound files`).
nlohmann::json clipJSON(const std::string& name, const ClipFeatures& f);

// Models directory: --models, else $SXSW_SOUND_MODELS. Empty when neither is set.
std::filesystem::path modelsDir(const std::string& flag);

}  // namespace sxsw
