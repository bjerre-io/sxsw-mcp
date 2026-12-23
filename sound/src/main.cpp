// sxsw-sound: the SXSW tracker's sound analysis worker (changes/sound-analysis.md).
//
//   sxsw-sound serve  [connection] [--models DIR] [--wait SECONDS] [--replace-model-set]
//   sxsw-sound once   --year N [connection] [--models DIR] [--replace-model-set]
//   sxsw-sound files  [--models DIR] clip.mp3 [...]   one JSON line per clip (trial fields)
//   sxsw-sound model-set                               print the model_set string
//
// connection: --socket PATH (the server's Unix socket, no token), or
//             --api https://.../sxsw/api --token-file FILE (bearer token, never on the
//             command line). Environment fallbacks: SXSW_SOUND_SOCKET, SXSW_SOUND_API,
//             SXSW_SOUND_TOKEN_FILE, SXSW_SOUND_MODELS.
#include <csignal>
#include <cstdlib>
#include <fstream>
#include <print>
#include <sstream>
#include <string>
#include <unistd.h>
#include <vector>

#include "analyse.h"
#include "http.h"
#include "memfd.h"
#include "worker.h"

using namespace sxsw;

namespace {

int usage() {
  std::println(stderr,
               "usage:\n"
               "  sxsw-sound serve [--socket PATH | --api URL --token-file FILE] [--models DIR] [--wait S] "
               "[--replace-model-set]\n"
               "  sxsw-sound once --year N [--socket PATH | --api URL --token-file FILE] [--models DIR] "
               "[--replace-model-set]\n"
               "  sxsw-sound files [--models DIR] clip.mp3 [...]\n"
               "  sxsw-sound model-set\n"
               "env: SXSW_SOUND_MODELS, SXSW_SOUND_SOCKET, SXSW_SOUND_API, SXSW_SOUND_TOKEN_FILE");
  return 2;
}

std::string env(const char* k) {
  const char* v = std::getenv(k);
  return v ? v : "";
}

void onSignal(int) {
  if (Worker::waiting) _exit(0);  // idle: nothing to finish
  Worker::stop = true;
}

struct Args {
  std::string cmd, socket, api, tokenFile, models;
  int year = 0, wait = 0;
  bool replace = false;
  std::vector<std::string> files;
};

bool parse(int argc, char** argv, Args& a) {
  if (argc < 2) return false;
  a.cmd = argv[1];
  for (int i = 2; i < argc; ++i) {
    std::string s = argv[i];
    auto val = [&](std::string& out) {
      if (i + 1 >= argc) return false;
      out = argv[++i];
      return true;
    };
    std::string v;
    if (s == "--socket") {
      if (!val(a.socket)) return false;
    } else if (s == "--api") {
      if (!val(a.api)) return false;
    } else if (s == "--token-file") {
      if (!val(a.tokenFile)) return false;
    } else if (s == "--models") {
      if (!val(a.models)) return false;
    } else if (s == "--year") {
      if (!val(v)) return false;
      a.year = std::atoi(v.c_str());
    } else if (s == "--wait") {
      if (!val(v)) return false;
      a.wait = std::atoi(v.c_str());
    } else if (s == "--replace-model-set") {
      a.replace = true;
    } else if (s == "--token") {
      std::println(stderr, "a token is never taken on the command line: use --token-file");
      return false;
    } else if (s.starts_with("--")) {
      std::println(stderr, "unknown flag {}", s);
      return false;
    } else {
      a.files.push_back(s);
    }
  }
  if (a.socket.empty()) a.socket = env("SXSW_SOUND_SOCKET");
  if (a.api.empty()) a.api = env("SXSW_SOUND_API");
  if (a.tokenFile.empty()) a.tokenFile = env("SXSW_SOUND_TOKEN_FILE");
  return true;
}

int files(const Args& a) {
  if (a.files.empty()) return usage();
  Analyser an(modelsDir(a.models));
  int rc = 0;
  for (auto& path : a.files) {
    try {
      std::ifstream in(path, std::ios::binary);
      if (!in) throw std::runtime_error("cannot read");
      std::stringstream ss;
      ss << in.rdbuf();
      MemFile mem(ss.str());  // the same in-memory path as the worker
      auto f = an.analyse(mem.path());
      if (!f) {
        std::println(stderr, "{}: too short", path);
        continue;
      }
      auto name = path.substr(path.find_last_of('/') + 1);
      std::println("{}", clipJSON(name, *f).dump());
      std::fflush(stdout);
    } catch (const std::exception& e) {
      std::println(stderr, "{}: {}", path, e.what());
      rc = 1;
    }
  }
  return rc;
}

}  // namespace

int main(int argc, char** argv) {
  Args a;
  if (!parse(argc, argv, a)) return usage();
  try {
    if (a.cmd == "model-set") {
      std::println("{}", modelSet());
      return 0;
    }
    if (a.cmd == "files") return files(a);
    if (a.cmd != "serve" && a.cmd != "once") return usage();
    if (a.cmd == "once" && a.year == 0) return usage();
    std::string token;
    if (a.socket.empty() && !a.tokenFile.empty()) token = readToken(a.tokenFile);
    Api api(a.socket, a.socket.empty() ? a.api : "", token);
    token.assign(token.size(), '\0');
    Analyser an(modelsDir(a.models));
    struct sigaction sa{};
    sa.sa_handler = onSignal;
    sigaction(SIGTERM, &sa, nullptr);
    sigaction(SIGINT, &sa, nullptr);
    Worker w(api, an, a.replace);
    if (a.cmd == "once") {
      auto st = w.runYear(a.year);
      return st.conflict ? 3 : st.errors > 0 ? 1 : 0;
    }
    int wait = a.wait > 0 ? a.wait : (a.socket.empty() ? 60 : 240);
    if (!a.socket.empty()) wait = std::min(wait, 300);
    else wait = std::min(wait, 85);
    return w.serve(wait);
  } catch (const std::exception& e) {
    std::println(stderr, "sxsw-sound: {}", e.what());
    return 1;
  }
}
