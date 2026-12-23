// One artist's result for POST /v1/sound/{artist_id} (changes/sound-analysis.md,
// "What is computed"; field rules in sxsw-mcp internal/sound/routes.go).
#pragma once

#include <string>
#include <vector>

#include <nlohmann/json.hpp>

#include "analyse.h"

namespace sxsw {

// An analysed clip with where it came from.
struct Clip {
  std::string source;  // deezer | itunes
  std::string trackId;
  std::string title;
  ClipFeatures f;
};

// foldTempo: half/double time into 70-180 BPM.
double foldTempo(double bpm);

// tempoFeel: slow (< 95), fast (> 135), else mid, by the share of tracks (folded);
// "mixed" when no class has a majority.
std::string tempoFeel(const std::vector<double>& bpms);

// spread: mean cosine distance of the embeddings from their mean.
double spread(const std::vector<std::vector<float>>& embeddings);

constexpr double kUnsureBelow = 0.12;
constexpr int kTop = 5;

// summarise builds the body. status: ok with >= 2 clips; too_few_clips with 0 or 1
// (one clip: its features and track, no embedding); no_identity when the artist has
// no source at all (hasSource false). replaceModelSet only from --replace-model-set.
nlohmann::json summarise(const std::vector<Clip>& clips, const Classes& classes, bool hasSource,
                         const std::string& modelSet, bool replaceModelSet = false);

// checkBody: the server's field rules (internal/sound/routes.go Result.validate and
// its DisallowUnknownFields), so a body the server would refuse is caught here. Empty
// when fine, else the reason.
std::string checkBody(const nlohmann::json& body);

}  // namespace sxsw
