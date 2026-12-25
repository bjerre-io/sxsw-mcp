#include "http.h"

#include <curl/curl.h>

#include <fstream>
#include <mutex>
#include <stdexcept>

namespace sxsw {
namespace {

constexpr const char* kUserAgent = "sxsw-sound/0.1";

struct Sink {
  std::string* out;
  size_t max;
  bool overflow = false;
};

size_t write(char* p, size_t size, size_t n, void* user) {
  auto* s = static_cast<Sink*>(user);
  size_t len = size * n;
  if (s->out->size() + len > s->max) {
    s->overflow = true;
    return 0;
  }
  s->out->append(p, len);
  return len;
}

void globalInit() {
  static std::once_flag once;
  std::call_once(once, [] { curl_global_init(CURL_GLOBAL_DEFAULT); });
}

}  // namespace

Curl::Curl() {
  globalInit();
  h_ = curl_easy_init();
  if (!h_) throw std::runtime_error("curl_easy_init failed");
}

Curl::~Curl() { curl_easy_cleanup(static_cast<CURL*>(h_)); }

Response Curl::get(const std::string& url, const Options& o) { return perform(url, nullptr, o); }

Response Curl::post(const std::string& url, const std::string& json, const Options& o) {
  return perform(url, &json, o);
}

Response Curl::perform(const std::string& url, const std::string* postBody, const Options& o) {
  auto* h = static_cast<CURL*>(h_);
  curl_easy_reset(h);
  Response r;
  Sink sink{&r.body, o.maxBytes};
  curl_easy_setopt(h, CURLOPT_URL, url.c_str());
  curl_easy_setopt(h, CURLOPT_USERAGENT, kUserAgent);
  curl_easy_setopt(h, CURLOPT_WRITEFUNCTION, write);
  curl_easy_setopt(h, CURLOPT_WRITEDATA, &sink);
  curl_easy_setopt(h, CURLOPT_NOSIGNAL, 1L);
  curl_easy_setopt(h, CURLOPT_TIMEOUT, static_cast<long>(o.timeout.count()));
  curl_easy_setopt(h, CURLOPT_CONNECTTIMEOUT, 15L);
  curl_easy_setopt(h, CURLOPT_ACCEPT_ENCODING, "");
  if (!o.unixSocket.empty()) curl_easy_setopt(h, CURLOPT_UNIX_SOCKET_PATH, o.unixSocket.c_str());
  if (o.httpsOnly) {
    curl_easy_setopt(h, CURLOPT_PROTOCOLS_STR, "https");
    curl_easy_setopt(h, CURLOPT_REDIR_PROTOCOLS_STR, "https");
  }
  if (o.follow) {
    curl_easy_setopt(h, CURLOPT_FOLLOWLOCATION, 1L);
    curl_easy_setopt(h, CURLOPT_MAXREDIRS, 5L);
  }
  struct curl_slist* headers = nullptr;
  std::string auth;
  if (!o.bearer.empty()) {
    auth = "Authorization: Bearer " + o.bearer;
    headers = curl_slist_append(headers, auth.c_str());
  }
  if (postBody) {
    headers = curl_slist_append(headers, "Content-Type: application/json");
    curl_easy_setopt(h, CURLOPT_POST, 1L);
    curl_easy_setopt(h, CURLOPT_POSTFIELDS, postBody->data());
    curl_easy_setopt(h, CURLOPT_POSTFIELDSIZE_LARGE, static_cast<curl_off_t>(postBody->size()));
  }
  headers = curl_slist_append(headers, "Accept: application/json, audio/mpeg, */*");
  curl_easy_setopt(h, CURLOPT_HTTPHEADER, headers);
  CURLcode rc = curl_easy_perform(h);
  curl_slist_free_all(headers);
  auth.assign(auth.size(), '\0');
  if (rc == CURLE_OK) curl_easy_getinfo(h, CURLINFO_RESPONSE_CODE, &r.status);
  // Leave no URL or header in the reused handle.
  curl_easy_reset(h);
  if (rc != CURLE_OK) {
    r.error = sink.overflow ? "response too large" : curl_easy_strerror(rc);
    r.status = 0;
    r.final = sink.overflow || rc == CURLE_URL_MALFORMAT || rc == CURLE_UNSUPPORTED_PROTOCOL;
    r.body.clear();
  }
  return r;
}

bool passing(const Response& r) {
  if (r.status == 0) return !r.final;
  return r.status == 408 || r.status == 429 || r.status >= 500;
}

Api::Api(std::string socket, std::string base, std::string token)
    : socket_(std::move(socket)), base_(std::move(base)), token_(std::move(token)) {
  while (!base_.empty() && base_.back() == '/') base_.pop_back();
  if (socket_.empty() && base_.empty()) throw std::runtime_error("want --socket PATH or --api URL");
  if (socket_.empty() && !base_.starts_with("https://")) throw std::runtime_error("--api: want an https:// URL");
  if (socket_.empty() && token_.empty()) throw std::runtime_error("--api needs --token-file");
}

Curl::Options Api::opts(std::chrono::seconds timeout) const {
  Curl::Options o;
  o.timeout = timeout;
  if (!socket_.empty()) {
    o.unixSocket = socket_;
  } else {
    o.bearer = token_;
    o.httpsOnly = true;
  }
  return o;
}

std::string Api::url(const std::string& path) const {
  return (socket_.empty() ? base_ : std::string("http://localhost")) + path;
}

Response Api::get(const std::string& path, std::chrono::seconds timeout) { return curl_.get(url(path), opts(timeout)); }

Response Api::post(const std::string& path, const nlohmann::json& body) {
  return curl_.post(url(path), body.dump(), opts(std::chrono::seconds(60)));
}

std::string readToken(const std::string& file) {
  std::ifstream in(file);
  if (!in) throw std::runtime_error("cannot read the token file");
  std::string t;
  std::getline(in, t);
  auto b = t.find_first_not_of(" \t\r\n");
  auto e = t.find_last_not_of(" \t\r\n");
  if (b == std::string::npos) throw std::runtime_error("the token file is empty");
  return t.substr(b, e - b + 1);
}

std::string urlEncode(const std::string& s) {
  static const char* hex = "0123456789ABCDEF";
  std::string out;
  for (unsigned char c : s) {
    if ((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' ||
        c == '.' || c == '~') {
      out += static_cast<char>(c);
    } else {
      out += '%';
      out += hex[c >> 4];
      out += hex[c & 15];
    }
  }
  return out;
}

}  // namespace sxsw
