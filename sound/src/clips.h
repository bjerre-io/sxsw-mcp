// Which clips (changes/sound-analysis.md, "Which clips"; D-21 no clip without an
// identity). Pure functions on the sources' JSON, so they are tested without network.
#pragma once

#include <optional>
#include <set>
#include <string>
#include <vector>

#include <nlohmann/json.hpp>

namespace sxsw {

constexpr int kMaxClips = 5;
constexpr int kMinSeconds = 60;

struct Candidate {
  std::string source;   // deezer | itunes
  std::string trackId;
  std::string title;
  std::string preview;  // signed, expiring: never stored or logged
};

// deezerError: Deezer answers 200 with {"error": {...}} too. "quota" (code 4, rate
// limit: back off and retry), "none" (no error), else "other: <message>".
std::string deezerError(const nlohmann::json& body);

// deezerCandidates: from GET /artist/{id}/top?limit=15, in order: tracks of at least
// 60 s with a preview whose title isn't skipped (intro, remix, live, ...); first five.
// With artistId, a track whose main artist (`artist.id`) is someone else is skipped:
// Deezer lists guest appearances among an artist's top tracks (Buddy Red on T.I.'s
// "BIG DOG"), and those clips are the other act's sound.
std::vector<Candidate> deezerCandidates(const nlohmann::json& body, const std::string& artistId = "");

// itunesPick: from an iTunes Search answer for "<artist> <topTrack>", the first song
// whose artistName folds to the artist and whose trackName folds to (or contains) the
// top track, with a preview, at least 60 s when the length is given, a title that
// isn't skipped, and not already taken (trackIds). A result by another artist is
// refused.
std::optional<Candidate> itunesPick(const nlohmann::json& body, const std::string& artist,
                                    const std::string& topTrack, const std::set<std::string>& taken);

}  // namespace sxsw
