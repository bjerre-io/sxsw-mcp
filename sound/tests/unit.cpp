// Unit tests without network or models: text folding, clip choice (Deezer filter,
// iTunes identity), the per-artist summary and the server's body rules.
#include <cmath>
#include <print>
#include <string>
#include <vector>

#include "clips.h"
#include "http.h"
#include "summary.h"
#include "text.h"

using namespace sxsw;
using json = nlohmann::json;

static int failures = 0;
#define CHECK(cond)                                                    \
  do {                                                                 \
    if (!(cond)) {                                                     \
      std::println(stderr, "{}:{}: CHECK failed: {}", __FILE__, __LINE__, #cond); \
      ++failures;                                                      \
    }                                                                  \
  } while (0)

static void testFold() {
  CHECK(fold("The Kairos") == "kairos");
  CHECK(fold("the kairos!") == "kairos");
  CHECK(fold("Björk") == "bjork");
  CHECK(fold("Beyoncé") == "beyonce");
  CHECK(fold("M¥SS KETA") == "mssketa");
  CHECK(fold("Amelia's Best Friend") == "ameliasbestfriend");
  CHECK(fold("Amelia’s Best Friend") == "ameliasbestfriend");
  CHECK(fold("Hall & Oates") == "hallandoates");
  CHECK(fold("Black Nylon.") == "blacknylon");
  CHECK(fold("Theatre") == "theatre");  // "the" only as a word
  CHECK(fold("ДДТ") == "ддт");          // non-Latin kept
  CHECK(fold("Łódź") == "lodz");
}

static void testSkipped() {
  CHECK(skippedTitle("Intro"));
  CHECK(skippedTitle("Song (Remix)"));
  CHECK(skippedTitle("Song - Live at KEXP"));
  CHECK(skippedTitle("Song (Acoustic Version)"));
  CHECK(skippedTitle("Skit 2"));
  CHECK(skippedTitle("Interlude: Rain"));
  CHECK(skippedTitle("Song [Stripped]"));
  CHECK(skippedTitle("SONG REMIX"));
  CHECK(!skippedTitle("Introvert"));    // whole words only
  CHECK(!skippedTitle("Alive"));
  CHECK(!skippedTitle("Deliverance"));
  CHECK(!skippedTitle("PARIS TEXAS"));
}

static void testDeezer() {
  json body = {{"data",
                {{{"id", 1}, {"title", "Intro"}, {"duration", 90}, {"preview", "https://p/1"}},
                 {{"id", 2}, {"title", "Song A"}, {"duration", 200}, {"preview", "https://p/2"}},
                 {{"id", 3}, {"title", "Song B (Remix)"}, {"duration", 200}, {"preview", "https://p/3"}},
                 {{"id", 4}, {"title", "Short"}, {"duration", 45}, {"preview", "https://p/4"}},
                 {{"id", 5}, {"title", "No preview"}, {"duration", 200}, {"preview", ""}},
                 {{"id", 6}, {"title", "Song C - Live"}, {"duration", 200}, {"preview", "https://p/6"}},
                 {{"id", 7}, {"title", "Song D"}, {"duration", 180}, {"preview", "https://p/7"}},
                 {{"id", 8}, {"title", "Song E"}, {"duration", 180}, {"preview", "https://p/8"}},
                 {{"id", 9}, {"title", "Song F"}, {"duration", 180}, {"preview", "https://p/9"}},
                 {{"id", 10}, {"title", "Song G"}, {"duration", 180}, {"preview", "https://p/10"}},
                 {{"id", 11}, {"title", "Song H"}, {"duration", 180}, {"preview", "https://p/11"}}}}};
  auto c = deezerCandidates(body);
  CHECK(c.size() == 5);
  if (c.size() == 5) {
    CHECK(c[0].trackId == "2" && c[0].title == "Song A" && c[0].source == "deezer");
    CHECK(c[1].trackId == "7");
    CHECK(c[4].trackId == "10");
  }
  CHECK(deezerError(json{{"error", {{"type", "Exception"}, {"message", "Quota limit exceeded"}, {"code", 4}}}}) ==
        "quota");
  CHECK(deezerError(json{{"error", {{"message", "no data"}, {"code", 800}}}}).starts_with("other"));
  CHECK(deezerError(body) == "none");
  CHECK(deezerCandidates(json{{"error", {{"code", 4}}}}).empty());
  // A guest appearance (main artist someone else) is skipped when the artist is known.
  json guest = {{"data",
                 {{{"id", 1}, {"title", "BIG DOG"}, {"duration", 180}, {"preview", "https://p/1"}, {"artist", {{"id", 2527}}}},
                  {{"id", 2}, {"title", "Bad News"}, {"duration", 180}, {"preview", "https://p/2"}, {"artist", {{"id", 180807067}}}},
                  {{"id", 3}, {"title", "Sexy"}, {"duration", 180}, {"preview", "https://p/3"}}}}};
  auto g = deezerCandidates(guest, "180807067");
  CHECK(g.size() == 2 && g[0].trackId == "2" && g[1].trackId == "3");  // no artist field: kept
  CHECK(deezerCandidates(guest).size() == 3);                            // no artist id: unchanged
}

static json itunes(std::string artist, std::string track, long long id, std::string preview = "https://a/p.m4a",
                   int ms = 200000) {
  return {{"kind", "song"},         {"artistName", artist}, {"trackName", track},
          {"trackId", id},          {"previewUrl", preview}, {"trackTimeMillis", ms}};
}

static void testItunes() {
  std::set<std::string> taken;
  // Another artist with the same song title: refused.
  json other = {{"results", {itunes("Kisser Band", "Heavy", 11), itunes("The Kissers", "Heavy", 12)}}};
  CHECK(!itunesPick(other, "Kisser", "Heavy", taken));
  // The right artist: accepted, through "the" and accents and a "(feat. ...)" suffix.
  json right = {{"results", {itunes("Somebody Else", "Heavy", 21), itunes("Kisser", "Heavy (feat. X)", 22)}}};
  auto p = itunesPick(right, "Kisser", "Heavy", taken);
  CHECK(p && p->trackId == "22" && p->source == "itunes");
  CHECK(itunesPick(json{{"results", {itunes("Beyonce", "Halo", 31)}}}, "Beyoncé", "Halo", taken));
  CHECK(itunesPick(json{{"results", {itunes("Kairos", "Sun", 32)}}}, "The Kairos", "Sun", taken));
  // Right artist, other song: refused.
  CHECK(!itunesPick(json{{"results", {itunes("Kisser", "Light", 41)}}}, "Kisser", "Heavy", taken));
  // A top track title with a suffix still matches the plain result title.
  CHECK(itunesPick(json{{"results", {itunes("Kisser", "Heavy", 42)}}}, "Kisser", "Heavy (Radio Edit)", taken));
  // Remix, no preview, too short, already taken: refused.
  CHECK(!itunesPick(json{{"results", {itunes("Kisser", "Heavy (Remix)", 51)}}}, "Kisser", "Heavy", taken));
  CHECK(!itunesPick(json{{"results", {itunes("Kisser", "Heavy", 52, "")}}}, "Kisser", "Heavy", taken));
  CHECK(!itunesPick(json{{"results", {itunes("Kisser", "Heavy", 53, "https://a", 30000)}}}, "Kisser", "Heavy", taken));
  taken.insert("54");
  CHECK(!itunesPick(json{{"results", {itunes("Kisser", "Heavy", 54)}}}, "Kisser", "Heavy", taken));
  CHECK(urlEncode("M¥SS KETA & co") == "M%C2%A5SS%20KETA%20%26%20co");
}

static ClipFeatures clip(double bpm, std::vector<float> emb, float topStyle = 0.5f) {
  ClipFeatures f;
  f.patches = 29;
  f.styles.assign(400, 0.001f);
  f.styles[7] = topStyle;
  f.styles[3] = topStyle / 2;
  f.embedding = std::move(emb);
  f.danceability = 0.8;
  f.voice = 0.9;
  f.approachability = 0.5;
  f.engagement = 0.4;
  f.moods.assign(56, 0.01f);
  f.moods[2] = 0.3f;
  f.instruments.assign(40, 0.02f);
  f.instruments[5] = 0.6f;
  f.bpm = bpm;
  f.bpmConf = 2.5;
  f.key = "A";
  f.scale = "minor";
  f.lufs = -8;
  f.lra = 4;
  return f;
}

static Classes classes() {
  Classes c;
  for (int i = 0; i < 400; ++i) c.styles.push_back("Rock---Style " + std::to_string(i));
  for (int i = 0; i < 56; ++i) c.moods.push_back("mood" + std::to_string(i));
  for (int i = 0; i < 40; ++i) c.instruments.push_back("inst" + std::to_string(i));
  return c;
}

static std::vector<float> unit(size_t i) {
  std::vector<float> v(1280, 0.0f);
  v[i] = 1;
  return v;
}

static void testSummary() {
  CHECK(foldTempo(60) == 120);
  CHECK(foldTempo(200) == 100);
  CHECK(foldTempo(86) == 86);
  CHECK(tempoFeel({80, 85, 120}) == "slow");
  CHECK(tempoFeel({144, 172, 86}) == "fast");      // 86 stays slow; 144 and 172 fast
  CHECK(tempoFeel({100, 120, 140, 85}) == "mixed");  // 2 mid of 4: no majority
  CHECK(tempoFeel({45}) == "slow");                  // 45 -> 90
  CHECK(tempoFeel({}) == "");

  // Spread: identical embeddings 0; orthogonal pair 1 - cos(45°).
  CHECK(std::abs(spread({unit(0), unit(0)})) < 1e-12);
  CHECK(std::abs(spread({unit(0), unit(1)}) - (1 - std::sqrt(0.5))) < 1e-9);

  auto C = classes();
  std::vector<Clip> clips = {{"deezer", "1", "One", clip(144, unit(0))},
                             {"deezer", "2", "Two", clip(172, unit(1))},
                             {"deezer", "3", "Three", clip(86, unit(0))}};
  auto b = summarise(clips, C, true, "ms-test");
  CHECK(checkBody(b) == "");
  CHECK(b["status"] == "ok" && b["clips"] == 3 && b["tracks"].size() == 3);
  CHECK(b["tempo_feel"] == "fast");
  CHECK(b["tempo_min"] == 86.0 && b["tempo_max"] == 172.0);
  CHECK(b["embedding"].size() == 1280);
  CHECK(b["styles"].size() == 5 && b["styles"][0]["genre"] == "Rock" && b["styles"][0]["style"] == "Style 7");
  CHECK(b["styles_unsure"] == false);
  CHECK(b["moods"].size() == 5 && b["moods"][0]["name"] == "mood2");
  CHECK(b["instruments"][0]["name"] == "inst5");
  CHECK(b["tracks"][0]["top_style"] == "Rock---Style 7" && b["tracks"][0]["mode"] == "minor");
  CHECK(!b.contains("replace_model_set"));
  CHECK(b["spread"].get<double>() > 0);

  // Unsure below 0.12.
  std::vector<Clip> unsure = {{"deezer", "1", "One", clip(120, unit(0), 0.1f)},
                              {"deezer", "2", "Two", clip(120, unit(0), 0.1f)}};
  auto u = summarise(unsure, C, true, "ms-test", true);
  CHECK(u["styles_unsure"] == true && u["tempo_feel"] == "mid" && u["replace_model_set"] == true);
  CHECK(std::abs(u["spread"].get<double>()) < 1e-12);
  CHECK(checkBody(u) == "");

  // One clip: too_few_clips, its track, no embedding.
  auto one = summarise({clips[0]}, C, true, "ms-test");
  CHECK(one["status"] == "too_few_clips" && one["clips"] == 1 && one["tracks"].size() == 1);
  CHECK(!one.contains("embedding") && !one.contains("spread"));
  CHECK(checkBody(one) == "");

  // None: too_few_clips with a source, no_identity without.
  auto none = summarise({}, C, true, "ms-test");
  CHECK(none["status"] == "too_few_clips" && none["clips"] == 0 && checkBody(none) == "");
  auto noid = summarise({}, C, false, "ms-test");
  CHECK(noid["status"] == "no_identity" && checkBody(noid) == "");
}

static void testBodyRules() {
  json ok = summarise({{"deezer", "1", "One", clip(120, unit(0))}, {"itunes", "9", "Two", clip(121, unit(1))}},
                      classes(), true, "ms");
  CHECK(checkBody(ok) == "");
  auto bad = ok;
  bad["unknown"] = 1;
  CHECK(checkBody(bad).starts_with("unknown field"));
  bad = ok;
  bad["clips"] = 3;
  CHECK(!checkBody(bad).empty());
  bad = ok;
  bad.erase("embedding");
  CHECK(checkBody(bad) == "status ok needs the embedding");
  bad = ok;
  bad["embedding"] = std::vector<float>(10, 1.0f);
  CHECK(!checkBody(bad).empty());
  bad = ok;
  bad["tracks"][1]["source"] = "spotify";
  CHECK(!checkBody(bad).empty());
  bad = ok;
  bad["tracks"][1]["track_id"] = "1";
  bad["tracks"][1]["source"] = "deezer";
  CHECK(checkBody(bad) == "tracks: sent twice");
  bad = ok;
  bad["voice"] = 1.2;
  CHECK(!checkBody(bad).empty());
  bad = ok;
  bad["tracks"][0]["extra"] = true;
  CHECK(!checkBody(bad).empty());
  bad = summarise({}, classes(), false, "ms");
  bad["embedding"] = std::vector<float>(1280, 1.0f);
  CHECK(!checkBody(bad).empty());
}

void testPassing() {
  auto status = [](long s) { return passing({s, "", "", false}); };
  for (long s : {0L, 408L, 429L, 500L, 503L}) CHECK(status(s));
  for (long s : {200L, 302L, 403L, 404L, 410L}) CHECK(!status(s));
  CHECK(!passing({0, "", "response too large", true}));
  // An address that can't be fetched is not asked for again.
  Curl c;
  Curl::Options o;
  o.httpsOnly = true;
  auto r = c.get("http://127.0.0.1:1/x.mp3", o);
  CHECK(r.status == 0 && !passing(r));
  r = c.get("https://127.0.0.1:1/x.mp3", o);
  CHECK(r.status == 0 && passing(r));
}

int main() {
  testFold();
  testSkipped();
  testDeezer();
  testItunes();
  testSummary();
  testBodyRules();
  testPassing();
  if (failures) {
    std::println(stderr, "{} checks failed", failures);
    return 1;
  }
  std::println("unit tests passed");
  return 0;
}
