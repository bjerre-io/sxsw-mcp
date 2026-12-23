#include "text.h"

#include <array>
#include <cstdint>
#include <vector>

namespace sxsw {
namespace {

// UTF-8 to code points; an invalid byte becomes U+FFFD.
std::vector<char32_t> decode(std::string_view s) {
  std::vector<char32_t> out;
  size_t i = 0;
  while (i < s.size()) {
    auto c = static_cast<unsigned char>(s[i]);
    int n = c < 0x80 ? 0 : (c >> 5) == 6 ? 1 : (c >> 4) == 14 ? 2 : (c >> 3) == 30 ? 3 : -1;
    char32_t cp = n == 0 ? c : n == 1 ? (c & 0x1F) : n == 2 ? (c & 0x0F) : (c & 0x07);
    bool ok = n >= 0 && i + n < s.size();
    for (int k = 1; ok && k <= n; ++k) {
      auto b = static_cast<unsigned char>(s[i + k]);
      if ((b >> 6) != 2) ok = false;
      cp = (cp << 6) | (b & 0x3F);
    }
    if (!ok) {
      out.push_back(0xFFFD);
      ++i;
      continue;
    }
    out.push_back(cp);
    i += n + 1;
  }
  return out;
}

void encode(char32_t cp, std::string& out) {
  if (cp < 0x80) {
    out += static_cast<char>(cp);
  } else if (cp < 0x800) {
    out += static_cast<char>(0xC0 | (cp >> 6));
    out += static_cast<char>(0x80 | (cp & 0x3F));
  } else if (cp < 0x10000) {
    out += static_cast<char>(0xE0 | (cp >> 12));
    out += static_cast<char>(0x80 | ((cp >> 6) & 0x3F));
    out += static_cast<char>(0x80 | (cp & 0x3F));
  } else {
    out += static_cast<char>(0xF0 | (cp >> 18));
    out += static_cast<char>(0x80 | ((cp >> 12) & 0x3F));
    out += static_cast<char>(0x80 | ((cp >> 6) & 0x3F));
    out += static_cast<char>(0x80 | (cp & 0x3F));
  }
}

// ASCII base letters (lower case) for U+00C0..U+017F; "" = not a letter (×, ÷),
// two letters for ligatures (æ, ß, œ, ...).
constexpr std::array<const char*, 0x180 - 0xC0> kLatin = {
    // C0-CF
    "a", "a", "a", "a", "a", "a", "ae", "c", "e", "e", "e", "e", "i", "i", "i", "i",
    // D0-DF
    "d", "n", "o", "o", "o", "o", "o", "", "o", "u", "u", "u", "u", "y", "th", "ss",
    // E0-EF
    "a", "a", "a", "a", "a", "a", "ae", "c", "e", "e", "e", "e", "i", "i", "i", "i",
    // F0-FF
    "d", "n", "o", "o", "o", "o", "o", "", "o", "u", "u", "u", "u", "y", "th", "y",
    // 100-11F
    "a", "a", "a", "a", "a", "a", "c", "c", "c", "c", "c", "c", "c", "c", "d", "d",
    "d", "d", "e", "e", "e", "e", "e", "e", "e", "e", "e", "e", "g", "g", "g", "g",
    // 120-13F
    "g", "g", "g", "g", "h", "h", "h", "h", "i", "i", "i", "i", "i", "i", "i", "i",
    "i", "i", "ij", "ij", "j", "j", "k", "k", "k", "l", "l", "l", "l", "l", "l", "l",
    // 140-15F
    "l", "l", "l", "n", "n", "n", "n", "n", "n", "n", "n", "n", "o", "o", "o", "o",
    "o", "o", "oe", "oe", "r", "r", "r", "r", "r", "r", "s", "s", "s", "s", "s", "s",
    // 160-17F
    "s", "s", "t", "t", "t", "t", "t", "t", "u", "u", "u", "u", "u", "u", "u", "u",
    "u", "u", "u", "u", "w", "w", "y", "y", "y", "z", "z", "z", "z", "z", "z", "s",
};

// Lower case with accents stripped, punctuation turned into spaces, "&" into " and ".
std::string simplify(std::string_view s) {
  std::string out;
  for (char32_t cp : decode(s)) {
    if (cp < 0x80) {
      char c = static_cast<char>(cp);
      if (c >= 'A' && c <= 'Z') c = static_cast<char>(c - 'A' + 'a');
      if ((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
        out += c;
      } else if (c == '&') {
        out += " and ";
      } else if (c == '\'') {
        // "don't" -> "dont"
      } else {
        out += ' ';
      }
    } else if (cp >= 0xC0 && cp < 0x180) {
      out += kLatin[cp - 0xC0];
    } else if (cp == 0x2019 || cp == 0x2018) {
      // typographic apostrophes, as '
    } else if (cp < 0xC0 || (cp >= 0x2000 && cp < 0x2070) || cp == 0xFFFD) {
      out += ' ';  // Latin-1 symbols (¥, ¡, ·), general punctuation
    } else {
      // Lower case for Greek and Cyrillic capitals; other scripts as they are.
      if ((cp >= 0x391 && cp <= 0x3A9) || (cp >= 0x410 && cp <= 0x42F)) cp += 0x20;
      else if (cp >= 0x400 && cp <= 0x40F) cp += 0x50;
      encode(cp, out);
    }
  }
  return out;
}

bool isWordChar(char c) { return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'); }

}  // namespace

std::string fold(std::string_view s) {
  std::string t = simplify(s);
  // Leading "the ".
  size_t i = t.find_first_not_of(' ');
  if (i != std::string::npos && t.compare(i, 4, "the ") == 0) t.erase(0, i + 4);
  std::string out;
  for (char c : t)
    if (c != ' ') out += c;
  return out;
}

bool skippedTitle(std::string_view title) {
  static constexpr std::array<std::string_view, 7> words = {"intro",    "interlude", "skit",    "remix",
                                                             "live",     "acoustic",  "stripped"};
  std::string t = simplify(title);
  size_t i = 0;
  while (i < t.size()) {
    while (i < t.size() && !isWordChar(t[i])) ++i;
    size_t j = i;
    while (j < t.size() && isWordChar(t[j])) ++j;
    std::string_view w(t.data() + i, j - i);
    for (auto k : words)
      if (w == k) return true;
    i = j;
  }
  return false;
}

std::string baseTitle(std::string_view title) {
  std::string t(title);
  for (;;) {
    while (!t.empty() && t.back() == ' ') t.pop_back();
    if (t.empty()) break;
    char close = t.back();
    if (close != ')' && close != ']') break;
    char open = close == ')' ? '(' : '[';
    size_t p = t.rfind(open);
    if (p == std::string::npos || p == 0) break;
    t.erase(p);
  }
  if (size_t p = t.find(" - "); p != std::string::npos && p > 0) t.erase(p);
  return t;
}

bool sameArtist(std::string_view resultArtist, std::string_view artist) {
  std::string a = fold(artist);
  return !a.empty() && fold(resultArtist) == a;
}

bool sameTrack(std::string_view resultTrack, std::string_view topTrack) {
  std::string r = fold(resultTrack);
  std::string base = baseTitle(topTrack);
  for (std::string_view want : {topTrack, std::string_view(base)}) {
    std::string w = fold(want);
    if (!w.empty() && r.find(w) != std::string::npos) return true;
  }
  return false;
}

}  // namespace sxsw
