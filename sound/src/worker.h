// The run loop: wait for a run, take the year's work list, analyse each artist's
// clips in memory, post the results and the run report.
#pragma once

#include <atomic>
#include <chrono>
#include <optional>
#include <set>
#include <string>

#include <nlohmann/json.hpp>

#include "analyse.h"
#include "http.h"

namespace sxsw {

struct RunStats {
  int analysed = 0;  // results posted
  int errors = 0;    // artists left for the next run (sources or server unreachable)
  bool conflict = false;  // 409 model_set_conflict: the run stopped
  std::string notes;
};

class Worker {
 public:
  Worker(Api& api, Analyser& analyser, bool replaceModelSet);

  // runYear: one pass over GET /v1/sound/todo?year=, then POST /v1/sound/runs.
  RunStats runYear(int year);

  // serve: GET /v1/sound/wait in a loop; a run for each {"run": true}. Returns the
  // process exit code (3 after a model_set conflict).
  int serve(int waitSeconds);

  static std::atomic<bool> stop;     // SIGTERM/SIGINT: finish the artist, then stop
  static std::atomic<bool> waiting;  // idle in GET /wait: a signal exits at once

 private:
  enum class Outcome { Posted, Error, Conflict };
  Outcome artist(const nlohmann::json& a, int year);

  // Network with retries; nullopt when the source stayed unreachable. A preview that is
  // gone is an empty string.
  std::optional<nlohmann::json> deezerTop(const std::string& id);
  std::optional<nlohmann::json> itunesSearch(const std::string& term);
  std::optional<std::string> download(const std::string& url);

  Api& api_;
  Analyser& analyser_;
  Curl web_;
  bool replace_;
  bool replaceSent_ = false;
  std::chrono::steady_clock::time_point lastDeezer_{}, lastItunes_{};
};

}  // namespace sxsw
