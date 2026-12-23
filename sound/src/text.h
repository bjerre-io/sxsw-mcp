// Text rules for choosing clips (changes/sound-analysis.md, "Which clips").
#pragma once

#include <string>
#include <string_view>

namespace sxsw {

// fold: lower case, Latin accents stripped (Latin-1 and Latin Extended-A), "&" read
// as "and", a leading "the " dropped, then everything but letters and digits removed.
// Characters outside Latin (kana, Cyrillic, ...) are kept as they are.
std::string fold(std::string_view s);

// skippedTitle: the title says intro, interlude, skit, remix, live, acoustic or
// stripped (whole words, any case): such tracks are not analysed.
bool skippedTitle(std::string_view title);

// baseTitle: a title without a trailing "(...)"/"[...]" part or " - ..." suffix
// ("Song (feat. X)" -> "Song"), for matching a top track against a search result.
std::string baseTitle(std::string_view title);

// sameArtist / sameTrack: the iTunes identity rule (D-21). The result's artist name
// must fold to the artist's name; its track title must fold to, or contain, the top
// track's title.
bool sameArtist(std::string_view resultArtist, std::string_view artist);
bool sameTrack(std::string_view resultTrack, std::string_view topTrack);

}  // namespace sxsw
