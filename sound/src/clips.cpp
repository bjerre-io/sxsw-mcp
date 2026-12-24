#include "clips.h"

#include "text.h"

namespace sxsw {

using json = nlohmann::json;

namespace {

std::string idString(const json& v) {
  if (v.is_string()) return v.get<std::string>();
  if (v.is_number_integer()) return std::to_string(v.get<long long>());
  if (v.is_number_unsigned()) return std::to_string(v.get<unsigned long long>());
  return "";
}

std::string str(const json& o, const char* k) {
  auto it = o.find(k);
  return it != o.end() && it->is_string() ? it->get<std::string>() : "";
}

}  // namespace

std::string deezerError(const json& body) {
  if (!body.is_object() || !body.contains("error")) return "none";
  const json& e = body["error"];
  if (e.is_object()) {
    int code = e.value("code", 0);
    if (code == 4) return "quota";
    return "other: " + e.value("message", std::string("error ") + std::to_string(code));
  }
  return "other: error";
}

std::vector<Candidate> deezerCandidates(const json& body, const std::string& artistId) {
  std::vector<Candidate> out;
  if (!body.is_object() || !body.contains("data") || !body["data"].is_array()) return out;
  std::set<std::string> seen;
  for (const json& t : body["data"]) {
    if (static_cast<int>(out.size()) >= kMaxClips) break;
    if (!t.is_object()) continue;
    std::string title = str(t, "title");
    std::string preview = str(t, "preview");
    std::string id = t.contains("id") ? idString(t["id"]) : "";
    double duration = t.contains("duration") && t["duration"].is_number() ? t["duration"].get<double>() : 0;
    if (id.empty() || title.empty() || preview.empty() || duration < kMinSeconds || skippedTitle(title)) continue;
    if (!t.value("readable", true)) continue;
    if (!artistId.empty() && t.contains("artist") && t["artist"].is_object() && t["artist"].contains("id") &&
        idString(t["artist"]["id"]) != artistId)
      continue;
    if (!seen.insert(id).second) continue;
    out.push_back({"deezer", id, title, preview});
  }
  return out;
}

std::optional<Candidate> itunesPick(const json& body, const std::string& artist, const std::string& topTrack,
                                    const std::set<std::string>& taken) {
  if (!body.is_object() || !body.contains("results") || !body["results"].is_array()) return std::nullopt;
  for (const json& r : body["results"]) {
    if (!r.is_object()) continue;
    if (r.contains("kind") && str(r, "kind") != "song") continue;
    std::string name = str(r, "trackName");
    std::string preview = str(r, "previewUrl");
    std::string id = r.contains("trackId") ? idString(r["trackId"]) : "";
    if (id.empty() || name.empty() || preview.empty() || taken.contains(id)) continue;
    if (!sameArtist(str(r, "artistName"), artist)) continue;
    if (!sameTrack(name, topTrack)) continue;
    if (skippedTitle(name)) continue;
    if (r.contains("trackTimeMillis") && r["trackTimeMillis"].is_number() &&
        r["trackTimeMillis"].get<double>() < kMinSeconds * 1000.0)
      continue;
    return Candidate{"itunes", id, name, preview};
  }
  return std::nullopt;
}

}  // namespace sxsw
