// Fixtures (changes/sound-analysis.md, Tests): a click track at 120 BPM and an
// A minor chord, made in memory as WAV and analysed through the memfd path; no
// network. Needs the models: fixtures <models dir>.
#include <cmath>
#include <cstdint>
#include <numbers>
#include <print>
#include <string>
#include <vector>

#include "analyse.h"
#include "memfd.h"

using namespace sxsw;

static std::string wav(const std::vector<float>& x, int rate) {
  auto le = [](std::string& s, uint32_t v, int n) {
    for (int i = 0; i < n; ++i) s += static_cast<char>((v >> (8 * i)) & 0xFF);
  };
  std::string s = "RIFF";
  le(s, static_cast<uint32_t>(36 + x.size() * 2), 4);
  s += "WAVEfmt ";
  le(s, 16, 4);
  le(s, 1, 2);  // PCM
  le(s, 1, 2);  // mono
  le(s, static_cast<uint32_t>(rate), 4);
  le(s, static_cast<uint32_t>(rate * 2), 4);
  le(s, 2, 2);
  le(s, 16, 2);
  s += "data";
  le(s, static_cast<uint32_t>(x.size() * 2), 4);
  for (float v : x) le(s, static_cast<uint16_t>(static_cast<int16_t>(std::lround(std::clamp(v, -1.f, 1.f) * 32000))), 2);
  return s;
}

int main(int argc, char** argv) {
  if (argc < 2) {
    std::println(stderr, "usage: fixtures <models dir>");
    return 2;
  }
  Analyser an(argv[1]);
  constexpr int rate = 44100;
  constexpr double seconds = 30;
  const auto n = static_cast<size_t>(rate * seconds);
  int fail = 0;

  // Clicks: a 20 ms decaying 1 kHz burst every 0.5 s (120 BPM), accented on the bar.
  std::vector<float> click(n, 0.f);
  for (size_t beat = 0; beat * rate / 2 < n; ++beat) {
    size_t start = beat * rate / 2;
    float amp = beat % 4 == 0 ? 0.9f : 0.6f;
    for (size_t i = 0; i < rate / 50 && start + i < n; ++i)
      click[start + i] = amp * std::exp(-static_cast<float>(i) / 150.f) *
                         std::sin(2 * std::numbers::pi_v<float> * 1000.f * i / rate);
  }
  {
    MemFile m(wav(click, rate));
    auto f = an.analyse(m.path());
    double bpm = f ? f->bpm : 0;
    std::println("click track: {:.2f} BPM", bpm);
    if (!f || std::abs(bpm - 120) > 1) {
      std::println(stderr, "click track: want 120 BPM");
      ++fail;
    }
  }

  // A minor: A3, C4, E4 with a few harmonics.
  std::vector<float> chord(n, 0.f);
  for (double hz : {220.0, 261.63, 329.63})
    for (int h = 1; h <= 4; ++h)
      for (size_t i = 0; i < n; ++i)
        chord[i] += static_cast<float>(0.08 / h * std::sin(2 * std::numbers::pi * hz * h * i / rate));
  {
    MemFile m(wav(chord, rate));
    auto f = an.analyse(m.path());
    std::println("chord: {} {}", f ? f->key : "", f ? f->scale : "");
    if (!f || f->key != "A" || f->scale != "minor") {
      std::println(stderr, "chord: want A minor");
      ++fail;
    }
  }
  return fail ? 1 : 0;
}
