// parity: compares `sxsw-sound files` output (JSON lines) with the Python trial's
// clips.jsonl on the same clips (changes/sound-analysis.md, Tests).
//
//   parity <ours.jsonl> <trial clips.jsonl> [--min N]
//
// Per clip: patches equal; cosine of styles and of embeddings >= 0.999; BPM within
// 0.01, or (decoder drift, see README) the same BPM rounded and within 0.2; LUFS
// within 0.05; key and scale equal. At least N clips (default 10) compared.
#include <algorithm>
#include <cmath>
#include <fstream>
#include <map>
#include <print>
#include <string>

#include <nlohmann/json.hpp>

using json = nlohmann::json;

static double cosine(const json& a, const json& b) {
  double dot = 0, na = 0, nb = 0;
  for (size_t i = 0; i < a.size(); ++i) {
    double x = a[i].get<double>(), y = b[i].get<double>();
    dot += x * y;
    na += x * x;
    nb += y * y;
  }
  return dot / std::sqrt(na * nb);
}

int main(int argc, char** argv) {
  if (argc < 3) {
    std::println(stderr, "usage: parity ours.jsonl trial.jsonl [--min N]");
    return 2;
  }
  size_t minClips = 10;
  if (argc >= 5 && std::string(argv[3]) == "--min") minClips = std::stoul(argv[4]);
  std::map<std::string, json> ref;
  {
    std::ifstream in(argv[2]);
    for (std::string l; std::getline(in, l);)
      if (!l.empty()) {
        auto j = json::parse(l);
        ref[j["path"].get<std::string>()] = j;
      }
  }
  std::ifstream in(argv[1]);
  size_t n = 0, bpmExact = 0;
  int bad = 0;
  double minStyles = 1, minEmb = 1, maxBpm = 0, maxLufs = 0, maxDance = 0;
  for (std::string l; std::getline(in, l);) {
    if (l.empty()) continue;
    auto o = json::parse(l);
    auto name = o["path"].get<std::string>();
    auto it = ref.find(name);
    if (it == ref.end()) {
      std::println(stderr, "{}: not in the trial", name);
      ++bad;
      continue;
    }
    const json& t = it->second;
    ++n;
    double cs = cosine(o["styles"], t["styles"]), ce = cosine(o["embedding"], t["embedding"]);
    double db = std::abs(o["bpm"].get<double>() - t["bpm"].get<double>());
    double dl = std::abs(o["lufs"].get<double>() - t["lufs"].get<double>());
    double dd = std::abs(o["danceability"].get<double>() - t["danceability"].get<double>());
    minStyles = std::min(minStyles, cs);
    minEmb = std::min(minEmb, ce);
    maxBpm = std::max(maxBpm, db);
    maxLufs = std::max(maxLufs, dl);
    maxDance = std::max(maxDance, dd);
    if (db <= 0.01) ++bpmExact;
    bool bpmOk = db <= 0.01 || (std::lround(o["bpm"].get<double>()) == std::lround(t["bpm"].get<double>()) && db <= 0.2);
    bool ok = o["patches"] == t["patches"] && cs >= 0.999 && ce >= 0.999 && bpmOk && dl <= 0.05 &&
              o["key"] == t["key"] && o["scale"] == t["scale"];
    if (!ok) {
      ++bad;
      std::println(stderr, "{}: styles {:.6f} embedding {:.6f} bpm {} vs {} lufs {} vs {} key {} {} vs {} {}", name, cs,
                   ce, o["bpm"].get<double>(), t["bpm"].get<double>(), o["lufs"].get<double>(),
                   t["lufs"].get<double>(), o["key"].get<std::string>(), o["scale"].get<std::string>(),
                   t["key"].get<std::string>(), t["scale"].get<std::string>());
    }
  }
  std::println("{} clips: min cosine styles {:.6f}, embeddings {:.6f}; max |dBPM| {:.4f} ({} within 0.01); "
               "max |dLUFS| {:.4f}; max |d danceability| {:.5f}",
               n, minStyles, minEmb, maxBpm, bpmExact, maxLufs, maxDance);
  if (n < minClips) {
    std::println(stderr, "only {} clips compared, want {}", n, minClips);
    return 1;
  }
  return bad ? 1 : 0;
}
