// HTTP with libcurl: the sxsw server's sound API (Unix socket, or HTTPS with a bearer
// token) and the public sources (Deezer, iTunes, preview CDNs; HTTPS only).
// Nothing here logs a URL, a token or a body.
#pragma once

#include <chrono>
#include <cstddef>
#include <string>

#include <nlohmann/json.hpp>

namespace sxsw {

struct Response {
  long status = 0;    // 0 when the request failed before an answer
  std::string body;
  std::string error;  // curl's message when status is 0
  bool final = false; // status 0 and it would be again: too large, or no address to fetch
};

// passing: the failure may be over later (no answer, too many requests, the server's own
// error), so it says nothing about what was asked for.
bool passing(const Response& r);

class Curl {
 public:
  Curl();
  ~Curl();
  Curl(const Curl&) = delete;
  Curl& operator=(const Curl&) = delete;

  struct Options {
    std::string unixSocket;   // connect here instead of the URL's host
    std::string bearer;       // Authorization: Bearer ... (never logged)
    bool httpsOnly = false;   // refuse http:// (and redirects to it)
    bool follow = false;      // follow redirects
    std::chrono::seconds timeout{30};
    size_t maxBytes = 8 << 20;
  };

  Response get(const std::string& url, const Options& o);
  Response post(const std::string& url, const std::string& json, const Options& o);

 private:
  Response perform(const std::string& url, const std::string* postBody, const Options& o);
  void* h_;
};

// Api: the sxsw server's /v1/sound routes.
class Api {
 public:
  // socket non-empty: plain HTTP over the Unix socket (no token). Otherwise base is
  // the API's HTTPS base URL (e.g. https://api.bjerre.io/sxsw/api) and token the
  // bearer token.
  Api(std::string socket, std::string base, std::string token);

  Response get(const std::string& path, std::chrono::seconds timeout = std::chrono::seconds(30));
  Response post(const std::string& path, const nlohmann::json& body);

 private:
  Curl::Options opts(std::chrono::seconds timeout) const;
  std::string url(const std::string& path) const;
  Curl curl_;
  std::string socket_, base_, token_;
};

// readToken: the first line of a file, trimmed. Throws when missing or empty.
std::string readToken(const std::string& file);

// urlEncode: percent-encoding for a query value.
std::string urlEncode(const std::string& s);

}  // namespace sxsw
