#include "worker.h"

#include <chrono>
#include <cstdio>
#include <print>
#include <thread>

#include "clips.h"
#include "memfd.h"
#include "summary.h"
#include "text.h"

namespace sxsw {

using json = nlohmann::json;
using namespace std::chrono_literals;

std::atomic<bool> Worker::stop{false};
std::atomic<bool> Worker::waiting{false};

namespace {

// Spacing between calls: Deezer allows 50 requests per 5 s; iTunes Search about 20
// a minute.
constexpr auto kDeezerGap = 200ms;
constexpr auto kItunesGap = 3100ms;
constexpr size_t kMaxPreviewBytes = 4 << 20;

void pace(std::chrono::steady_clock::time_point& last, std::chrono::milliseconds gap) {
  auto next = last + gap;
  auto now = std::chrono::steady_clock::now();
  if (now < next) std::this_thread::sleep_for(next - now);
  last = std::chrono::steady_clock::now();
}

// sleepFor: sleeps, but returns early when stopping.
void sleepFor(std::chrono::seconds d) {
  auto until = std::chrono::steady_clock::now() + d;
  while (!Worker::stop && std::chrono::steady_clock::now() < until) std::this_thread::sleep_for(200ms);
}

Curl::Options webOpts() {
  Curl::Options o;
  o.httpsOnly = true;
  o.follow = true;
  o.timeout = 30s;
  return o;
}

std::string serverError(const Response& r) {
  if (r.status == 0) return r.error;
  try {
    auto j = json::parse(r.body);
    return std::to_string(r.status) + " " + j.value("error", "") + ": " + j.value("error_description", "");
  } catch (...) {
    return "HTTP " + std::to_string(r.status);
  }
}

}  // namespace

Worker::Worker(Api& api, Analyser& analyser, bool replaceModelSet)
    : api_(api), analyser_(analyser), replace_(replaceModelSet) {}

std::optional<json> Worker::deezerTop(const std::string& id) {
  for (int attempt = 1; attempt <= 5 && !stop; ++attempt) {
    pace(lastDeezer_, kDeezerGap);
    auto r = web_.get("https://api.deezer.com/artist/" + urlEncode(id) + "/top?limit=15", webOpts());
    if (r.status == 200) {
      json j = json::parse(r.body, nullptr, false);
      if (j.is_discarded()) {
        std::println(stderr, "  deezer: answer is not JSON");
      } else {
        auto e = deezerError(j);
        if (e == "none") return j;
        if (e != "quota") {
          std::println(stderr, "  deezer: {}", e);
          return json::object();  // e.g. no such artist: no clips
        }
        std::println(stderr, "  deezer: rate limited, backing off");
      }
    } else {
      std::println(stderr, "  deezer: {}", r.status ? "HTTP " + std::to_string(r.status) : r.error);
    }
    sleepFor(std::chrono::seconds(5 * attempt));
  }
  return std::nullopt;
}

std::optional<json> Worker::itunesSearch(const std::string& term) {
  for (int attempt = 1; attempt <= 3 && !stop; ++attempt) {
    pace(lastItunes_, kItunesGap);
    auto r = web_.get("https://itunes.apple.com/search?term=" + urlEncode(term) + "&entity=song&limit=10", webOpts());
    if (r.status == 200) {
      json j = json::parse(r.body, nullptr, false);
      if (!j.is_discarded()) return j;
      std::println(stderr, "  itunes: answer is not JSON");
    } else {
      std::println(stderr, "  itunes: {}", r.status ? "HTTP " + std::to_string(r.status) : r.error);
    }
    sleepFor(r.status == 403 || r.status == 429 ? 60s : std::chrono::seconds(5 * attempt));
  }
  return std::nullopt;
}

std::optional<std::string> Worker::download(const std::string& url) {
  for (int attempt = 1; attempt <= 3 && !stop; ++attempt) {
    auto o = webOpts();
    o.maxBytes = kMaxPreviewBytes;
    auto r = web_.get(url, o);
    if (r.status == 200 && !r.body.empty()) return std::move(r.body);
    std::println(stderr, "  preview: {}", r.status ? "HTTP " + std::to_string(r.status) : r.error);
    if (!passing(r)) return std::string();  // expired, gone or no preview: not retried
    sleepFor(std::chrono::seconds(3 * attempt));
  }
  return std::nullopt;
}

Worker::Outcome Worker::artist(const json& a, int year) {
  const auto id = a.at("id").get<long long>();
  const auto name = a.value("name", std::string());
  const std::string deezerId = a.contains("deezer_id") && a["deezer_id"].is_string() ? a["deezer_id"].get<std::string>() : "";
  std::vector<std::string> topTracks;
  if (a.contains("top_tracks") && a["top_tracks"].is_array())
    for (auto& t : a["top_tracks"])
      if (t.is_string()) topTracks.push_back(t.get<std::string>());
  const bool hasSource = !deezerId.empty() || !topTracks.empty();
  std::println(stderr, "artist {} {} ({}): {}", id, name, a.value("reason", ""),
               deezerId.empty() ? "itunes fallback" : "deezer");

  // Candidates.
  std::vector<Candidate> cands;
  if (!deezerId.empty()) {
    auto top = deezerTop(deezerId);
    if (!top) return Outcome::Error;
    cands = deezerCandidates(*top, deezerId);
  } else {
    std::set<std::string> taken;
    for (auto& t : topTracks) {
      if (static_cast<int>(cands.size()) >= kMaxClips || stop) break;
      if (skippedTitle(t)) continue;
      auto res = itunesSearch(name + " " + t);
      if (!res) return Outcome::Error;
      if (auto c = itunesPick(*res, name, t, taken)) {
        taken.insert(c->trackId);
        cands.push_back(std::move(*c));
      }
    }
  }
  if (stop) return Outcome::Error;

  // Clips: downloaded into memory, analysed from a memfd, dropped.
  std::vector<Clip> clips;
  for (auto& c : cands) {
    if (stop) return Outcome::Error;
    auto bytes = download(c.preview);
    c.preview.assign(c.preview.size(), '\0');
    // Without an answer nothing is known of this track: a result now would stand for the
    // artist (for 30 days when it has too few clips), so it is left for the next run.
    if (!bytes) return Outcome::Error;
    if (bytes->empty()) continue;
    try {
      MemFile mem(*bytes);
      bytes->clear();
      bytes->shrink_to_fit();
      auto t0 = std::chrono::steady_clock::now();
      auto f = analyser_.analyse(mem.path());
      auto ms = std::chrono::duration_cast<std::chrono::milliseconds>(std::chrono::steady_clock::now() - t0).count();
      if (!f) {
        std::println(stderr, "  {} {} \"{}\": too short", c.source, c.trackId, c.title);
        continue;
      }
      std::println(stderr, "  {} {} \"{}\": {:.1f} BPM, {:.1f} LUFS ({} ms)", c.source, c.trackId, c.title, f->bpm,
                   f->lufs, ms);
      clips.push_back({c.source, c.trackId, c.title, std::move(*f)});
    } catch (const std::exception& e) {
      std::println(stderr, "  {} {} \"{}\": not analysed: {}", c.source, c.trackId, c.title, e.what());
    }
  }

  json body = summarise(clips, analyser_.classes(), hasSource, modelSet(), replace_ && !replaceSent_);
  if (auto why = checkBody(body); !why.empty()) {
    std::println(stderr, "  result refused before posting: {}", why);
    return Outcome::Error;
  }
  auto r = api_.post("/v1/sound/" + std::to_string(id), body);
  if (r.status == 409) {
    std::println(stderr, "  server: {}", serverError(r));
    std::println(stderr, "  stopping: the year has results from another model set; rerun with --replace-model-set to drop them");
    return Outcome::Conflict;
  }
  if (r.status != 200) {
    std::println(stderr, "  server: {}", serverError(r));
    return Outcome::Error;
  }
  if (body.contains("replace_model_set")) replaceSent_ = true;
  std::println(stderr, "  posted: {} with {} clips", body["status"].get<std::string>(), clips.size());
  (void)year;
  return Outcome::Posted;
}

RunStats Worker::runYear(int year) {
  RunStats st;
  auto r = api_.get("/v1/sound/todo?year=" + std::to_string(year));
  if (r.status != 200) {
    std::println(stderr, "todo {}: {}", year, serverError(r));
    st.errors = 1;
    st.notes = "work list unavailable";
    return st;
  }
  json todo = json::parse(r.body);
  auto& artists = todo.at("artists");
  std::println(stderr, "year {}: {} artists due, {} without a source; model set {}", year, artists.size(),
               todo.value("without_source", 0), modelSet());
  for (auto& a : artists) {
    if (stop) break;
    switch (artist(a, year)) {
      case Outcome::Posted: ++st.analysed; break;
      case Outcome::Error: ++st.errors; break;
      case Outcome::Conflict: st.conflict = true; break;
    }
    if (st.conflict) break;
  }
  if (st.conflict) st.notes = "stopped: model_set_conflict (" + modelSet() + ")";
  else if (stop) st.notes = "stopped early";
  json rep{{"year", year}, {"analysed", st.analysed}, {"errors", st.errors}, {"notes", st.notes}};
  auto rr = api_.post("/v1/sound/runs", rep);
  if (rr.status != 200) std::println(stderr, "runs: {}", serverError(rr));
  std::println(stderr, "year {}: {} analysed, {} errors{}", year, st.analysed, st.errors,
               st.notes.empty() ? "" : "; " + st.notes);
  return st;
}

int Worker::serve(int waitSeconds) {
  int backoff = 5;
  std::println(stderr, "waiting for runs (model set {})", modelSet());
  while (!stop) {
    waiting = true;
    if (stop) break;
    auto t0 = std::chrono::steady_clock::now();
    auto r = api_.get("/v1/sound/wait?timeout=" + std::to_string(waitSeconds), std::chrono::seconds(waitSeconds + 30));
    waiting = false;
    if (stop) break;
    if (r.status != 200) {
      std::println(stderr, "wait: {}", serverError(r));
      sleepFor(std::chrono::seconds(backoff));
      backoff = std::min(backoff * 2, 120);
      continue;
    }
    backoff = 5;
    json j = json::parse(r.body, nullptr, false);
    if (j.is_discarded() || !j.value("run", false)) {
      // A long poll that answers at once (a proxy, an old server): don't spin.
      if (std::chrono::steady_clock::now() - t0 < 1s) sleepFor(5s);
      continue;
    }
    int year = j.value("year", 0);
    if (year == 0) continue;
    auto st = runYear(year);
    if (st.conflict) return 3;
  }
  return 0;
}

}  // namespace sxsw
