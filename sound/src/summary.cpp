#include "summary.h"

#include <algorithm>
#include <cmath>
#include <numeric>
#include <set>

namespace sxsw {

using json = nlohmann::json;

double foldTempo(double bpm) {
  if (!(bpm > 0) || !std::isfinite(bpm)) return bpm;
  while (bpm < 70) bpm *= 2;
  while (bpm > 180) bpm /= 2;
  return bpm;
}

std::string tempoFeel(const std::vector<double>& bpms) {
  int slow = 0, mid = 0, fast = 0, n = 0;
  for (double b : bpms) {
    if (!(b > 0) || !std::isfinite(b)) continue;
    double t = foldTempo(b);
    (t < 95 ? slow : t > 135 ? fast : mid)++;
    ++n;
  }
  if (n == 0) return "";
  if (2 * slow > n) return "slow";
  if (2 * mid > n) return "mid";
  if (2 * fast > n) return "fast";
  return "mixed";
}

namespace {

double cosine(const std::vector<float>& a, const std::vector<double>& b) {
  double dot = 0, na = 0, nb = 0;
  for (size_t i = 0; i < a.size(); ++i) {
    dot += a[i] * b[i];
    na += double(a[i]) * a[i];
    nb += b[i] * b[i];
  }
  return dot / std::sqrt(na) / std::sqrt(nb);
}

template <typename Get>
std::vector<double> meanOf(const std::vector<Clip>& clips, Get get) {
  std::vector<double> acc;
  for (auto& c : clips) {
    const auto& v = get(c.f);
    if (acc.empty()) acc.assign(v.size(), 0.0);
    for (size_t i = 0; i < v.size() && i < acc.size(); ++i) acc[i] += v[i];
  }
  for (auto& x : acc) x /= static_cast<double>(clips.size());
  return acc;
}

template <typename Get>
double meanScalar(const std::vector<Clip>& clips, Get get) {
  double s = 0;
  for (auto& c : clips) s += get(c.f);
  return s / static_cast<double>(clips.size());
}

std::vector<size_t> topIdx(const std::vector<double>& v, size_t k) {
  std::vector<size_t> idx(v.size());
  std::iota(idx.begin(), idx.end(), 0);
  k = std::min(k, idx.size());
  std::partial_sort(idx.begin(), idx.begin() + static_cast<ptrdiff_t>(k), idx.end(),
                    [&](size_t a, size_t b) { return v[a] > v[b]; });
  idx.resize(k);
  return idx;
}

std::pair<std::string, std::string> splitStyle(const std::string& s) {
  auto p = s.find("---");
  if (p == std::string::npos) return {s, s};
  return {s.substr(0, p), s.substr(p + 3)};
}

double clamp01(double x) { return std::clamp(x, 0.0, 1.0); }

}  // namespace

double spread(const std::vector<std::vector<float>>& embeddings) {
  if (embeddings.empty()) return 0;
  std::vector<double> m(embeddings[0].size(), 0.0);
  for (auto& e : embeddings)
    for (size_t i = 0; i < m.size(); ++i) m[i] += e[i];
  for (auto& x : m) x /= static_cast<double>(embeddings.size());
  double s = 0;
  for (auto& e : embeddings) s += 1 - cosine(e, m);
  return std::max(0.0, s / static_cast<double>(embeddings.size()));
}

json summarise(const std::vector<Clip>& clips, const Classes& classes, bool hasSource,
               const std::string& modelSet, bool replaceModelSet) {
  json b;
  b["model_set"] = modelSet;
  b["clips"] = clips.size();
  if (clips.empty()) {
    b["status"] = hasSource ? "too_few_clips" : "no_identity";
    if (replaceModelSet) b["replace_model_set"] = true;
    return b;
  }
  b["status"] = clips.size() >= 2 ? "ok" : "too_few_clips";

  std::vector<double> bpms, folded;
  json tracks = json::array();
  for (auto& c : clips) {
    json t{{"source", c.source}, {"track_id", c.trackId}, {"title", c.title}};
    if (c.f.bpm > 0 && std::isfinite(c.f.bpm)) {
      t["bpm"] = c.f.bpm;
      t["bpm_conf"] = c.f.bpmConf;
      bpms.push_back(c.f.bpm);
      folded.push_back(foldTempo(c.f.bpm));
    }
    if (!c.f.key.empty()) t["key"] = c.f.key;
    if (c.f.scale == "major" || c.f.scale == "minor") t["mode"] = c.f.scale;
    if (std::isfinite(c.f.lufs)) t["lufs"] = c.f.lufs;
    if (!c.f.styles.empty() && c.f.styles.size() == classes.styles.size()) {
      auto it = std::max_element(c.f.styles.begin(), c.f.styles.end());
      t["top_style"] = classes.styles[static_cast<size_t>(it - c.f.styles.begin())];
    }
    tracks.push_back(std::move(t));
  }
  b["tracks"] = std::move(tracks);

  if (auto feel = tempoFeel(bpms); !feel.empty()) {
    b["tempo_feel"] = feel;
    b["tempo_min"] = *std::min_element(folded.begin(), folded.end());
    b["tempo_max"] = *std::max_element(folded.begin(), folded.end());
  }
  {
    double l = 0, r = 0;
    int n = 0;
    for (auto& c : clips)
      if (std::isfinite(c.f.lufs) && std::isfinite(c.f.lra)) {
        l += c.f.lufs;
        r += c.f.lra;
        ++n;
      }
    if (n > 0) {
      b["lufs"] = l / n;
      b["lra"] = std::max(0.0, r / n);
    }
  }
  b["danceability"] = clamp01(meanScalar(clips, [](const ClipFeatures& f) { return f.danceability; }));
  b["voice"] = clamp01(meanScalar(clips, [](const ClipFeatures& f) { return f.voice; }));
  b["approachability"] = clamp01(meanScalar(clips, [](const ClipFeatures& f) { return f.approachability; }));
  b["engagement"] = clamp01(meanScalar(clips, [](const ClipFeatures& f) { return f.engagement; }));

  auto scored = [&](const std::vector<double>& mean, const std::vector<std::string>& names) {
    json out = json::array();
    if (mean.size() != names.size()) return out;
    for (size_t i : topIdx(mean, kTop)) out.push_back({{"name", names[i]}, {"score", clamp01(mean[i])}});
    return out;
  };
  b["moods"] = scored(meanOf(clips, [](const ClipFeatures& f) -> auto& { return f.moods; }), classes.moods);
  b["instruments"] =
      scored(meanOf(clips, [](const ClipFeatures& f) -> auto& { return f.instruments; }), classes.instruments);

  auto styles = meanOf(clips, [](const ClipFeatures& f) -> auto& { return f.styles; });
  json st = json::array();
  if (styles.size() == classes.styles.size()) {
    auto top = topIdx(styles, kTop);
    for (size_t i : top) {
      auto [g, s] = splitStyle(classes.styles[i]);
      st.push_back({{"genre", g}, {"style", s}, {"score", clamp01(styles[i])}});
    }
    b["styles_unsure"] = top.empty() || styles[top[0]] < kUnsureBelow;
  }
  b["styles"] = std::move(st);

  // Embedding and spread only with two clips or more: one clip is never used for
  // neighbours (design, "Which clips").
  if (clips.size() >= 2) {
    std::vector<std::vector<float>> embs;
    for (auto& c : clips) embs.push_back(c.f.embedding);
    auto m = meanOf(clips, [](const ClipFeatures& f) -> auto& { return f.embedding; });
    std::vector<float> mf(m.begin(), m.end());
    b["embedding"] = mf;
    b["spread"] = spread(embs);
  }
  if (replaceModelSet) b["replace_model_set"] = true;
  return b;
}

std::string checkBody(const json& b) {
  static const std::set<std::string> known = {
      "model_set", "status", "clips", "tempo_feel", "tempo_min", "tempo_max", "lufs", "lra",
      "danceability", "voice", "approachability", "engagement", "moods", "instruments", "styles",
      "styles_unsure", "embedding", "spread", "tracks", "replace_model_set"};
  static const std::set<std::string> trackKnown = {"source", "track_id", "title", "bpm", "bpm_conf",
                                                   "key", "mode", "lufs", "top_style"};
  if (!b.is_object()) return "body: want an object";
  for (auto& [k, v] : b.items())
    if (!known.contains(k)) return "unknown field " + k;
  if (!b.contains("model_set") || !b["model_set"].is_string() || b["model_set"].get<std::string>().empty())
    return "model_set is required";
  if (!b.contains("clips") || !b["clips"].is_number_integer()) return "clips is required";
  const int clips = b["clips"].get<int>();
  const std::string status = b.value("status", "");
  const bool hasEmb = b.contains("embedding") && !b["embedding"].is_null();
  if (status == "ok") {
    if (clips < 2) return "status ok needs clips >= 2";
    if (!hasEmb) return "status ok needs the embedding";
  } else if (status == "too_few_clips") {
    if (clips > 1) return "status too_few_clips needs clips <= 1";
  } else if (status == "no_identity") {
    if (clips != 0 || hasEmb) return "status no_identity has no clips and no embedding";
  } else {
    return "status: want ok, too_few_clips or no_identity";
  }
  const json tracks = b.value("tracks", json::array());
  if (static_cast<int>(tracks.size()) != clips) return "clips and tracks differ";
  if (hasEmb) {
    if (!b["embedding"].is_array() || b["embedding"].size() != 1280) return "embedding: want 1280 floats";
    double n = 0;
    for (auto& x : b["embedding"]) n += x.get<double>() * x.get<double>();
    if (!(n > 0) || !std::isfinite(n)) return "embedding: zero or not finite";
  }
  for (const char* k : {"danceability", "voice", "approachability", "engagement"})
    if (b.contains(k) && (b[k].get<double>() < 0 || b[k].get<double>() > 1)) return std::string(k) + ": want 0-1";
  if (b.contains("tempo_feel")) {
    auto f = b["tempo_feel"].get<std::string>();
    if (f != "slow" && f != "mid" && f != "fast" && f != "mixed") return "tempo_feel: want slow, mid, fast or mixed";
  }
  // The database's checks (migrations/00006_artist_sound.sql).
  for (const char* k : {"tempo_min", "tempo_max"})
    if (b.contains(k) && !(b[k].get<double>() > 0)) return std::string(k) + ": want > 0";
  if (b.contains("tempo_min") && b.contains("tempo_max") && b["tempo_min"].get<double>() > b["tempo_max"].get<double>())
    return "tempo_min > tempo_max";
  for (const char* k : {"lra", "spread"})
    if (b.contains(k) && !(b[k].get<double>() >= 0)) return std::string(k) + ": want >= 0";
  for (const char* k : {"moods", "instruments"})
    for (auto& m : b.value(k, json::array())) {
      if (m.value("name", "").empty()) return std::string(k) + ": name is required";
      double s = m.value("score", -1.0);
      if (s < 0 || s > 1) return std::string(k) + " score: want 0-1";
    }
  for (auto& s : b.value("styles", json::array())) {
    if (s.value("genre", "").empty() || s.value("style", "").empty()) return "styles: genre and style are required";
    double sc = s.value("score", -1.0);
    if (sc < 0 || sc > 1) return "styles score: want 0-1";
  }
  std::set<std::string> seen;
  for (auto& t : tracks) {
    for (auto& [k, v] : t.items())
      if (!trackKnown.contains(k)) return "tracks: unknown field " + k;
    auto src = t.value("source", "");
    if (src != "deezer" && src != "itunes") return "tracks: source must be deezer or itunes";
    if (t.value("track_id", "").empty() || t.value("title", "").empty()) return "tracks: track_id and title are required";
    if (t.contains("mode") && t["mode"] != "major" && t["mode"] != "minor") return "tracks: mode must be major or minor";
    if (t.contains("bpm") && !(t["bpm"].get<double>() > 0)) return "tracks: bpm want > 0";
    if (t.contains("bpm_conf") && !(t["bpm_conf"].get<double>() >= 0)) return "tracks: bpm_conf want >= 0";
    if (!seen.insert(src + "/" + t.value("track_id", "")).second) return "tracks: sent twice";
  }
  return "";
}

}  // namespace sxsw
