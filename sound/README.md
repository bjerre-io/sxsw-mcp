# sound/: the `sxsw-sound` worker

The sound analysis worker (C++23, Essentia + ONNX Runtime, libcurl, nlohmann_json);
design: docver `sxsw-artist-insights/changes/sound-analysis.md`. For each artist the
server lists as due it picks up to five 30-second previews (Deezer top tracks, or
iTunes Search with an artist + title identity check), analyses them in memory and
posts one result per artist to the server's `/v1/sound` API.

## Run

```
sxsw-sound serve  [connection] [--models DIR] [--wait S] [--replace-model-set]
sxsw-sound once   --year N [connection] [--models DIR] [--replace-model-set]
sxsw-sound files  [--models DIR] clip.mp3 [...]   # one JSON line per clip (the trial's fields)
sxsw-sound model-set                              # prints the model_set string
```

- **connection**: `--socket PATH` (the server's Unix socket: plain HTTP, no token), or
  `--api https://api.bjerre.io/sxsw/api --token-file FILE` (a Rauthy token of the
  `sxsw-write` group, read from the file; never taken on the command line, never
  logged). Environment fallbacks: `SXSW_SOUND_SOCKET`, `SXSW_SOUND_API`,
  `SXSW_SOUND_TOKEN_FILE`.
- **models**: `--models DIR`, else `SXSW_SOUND_MODELS`. The directory holds
  `discogs-effnet-bsdynamic-1`, `danceability-discogs-effnet-1`,
  `voice_instrumental-discogs-effnet-1`, `approachability_2c-discogs-effnet-1`,
  `engagement_2c-discogs-effnet-1`, `mtg_jamendo_moodtheme-discogs-effnet-1` and
  `mtg_jamendo_instrument-discogs-effnet-1`, each as `.onnx` plus its `.json`
  metadata (class names), from essentia.upf.edu/models. They are CC BY-NC-ND 4.0:
  never in this repo.
- **serve** long-polls `GET /v1/sound/wait` (240 s on the socket, 60 s over HTTPS);
  on `{"run": true, "year": N}` it takes `GET /v1/sound/todo?year=N`, posts each
  artist (`POST /v1/sound/{id}`) and ends with `POST /v1/sound/runs`. Nothing is kept
  between runs: the server's due list is the state, so a restart just carries on.
  SIGTERM while idle exits at once; during a run it finishes the artist first.
- **Exit codes**: 0 fine; 1 errors (some artists left for the next run, or setup);
  2 usage; 3 the server answered 409 `model_set_conflict` (the year has results from
  another model set): the run stops. Rerun with `--replace-model-set` to drop the
  old results (those artists become due again); the flag is sent with the first
  result only.
- Logs go to stderr: artists, track ids and titles, BPM/LUFS, timings. No tokens,
  no preview URLs (they are signed).

## What it does per artist
1. **Clips** (D-21, no clip without an identity): with a Deezer id,
   `api.deezer.com/artist/{id}/top?limit=15`: tracks of at least 60 s with a preview
   whose title isn't intro, interlude, skit, remix, live, acoustic or stripped; the
   first five. Deezer's 200-with-`{"error":{"code":4}}` rate limit is backed off and
   retried. Without one, iTunes Search for "<artist> <top track>" per top track,
   keeping a song only when its folded `artistName` equals the folded artist name and
   its folded `trackName` contains the folded top-track title (fold: lower case,
   accents stripped, punctuation and a leading "the " dropped); up to five, at most
   one search every 3.1 s. A preview that is gone (4xx) or too large is left out; one
   that can't be had for now (no answer, 408, 429, 5xx, after three tries) leaves the
   whole artist for the next run, so a bad minute isn't stored as `too_few_clips`.
2. **Audio in memory**: the preview bytes go into an anonymous `memfd_create` file and
   Essentia's MonoLoader reads `/proc/self/fd/N`, so decoding and resampling are
   exactly MonoLoader's and nothing is written to a disk (checked with strace: the
   only file created is the memfd).
3. **Features** as the trial (`trial.py`): 16 kHz MonoLoader (resampleQuality 4) ->
   FrameCutter 512/256 -> TensorflowInputMusiCNN -> 128-frame patches, hop 62 ->
   effnet (`activations` -> styles, `embeddings`), heads on the per-patch embeddings;
   44.1 kHz MonoLoader -> RhythmExtractor2013 (multifeature), KeyExtractor (edma),
   LoudnessEBUR128 on the mono signal as stereo. ONNX sessions single-threaded,
   loaded once.
4. **Summary**: tempo feel slow (< 95) / mid / fast (> 135) by majority of the tracks
   after folding half/double time into 70-180, else mixed; tempo min/max (folded);
   LUFS, LRA and the four heads as means; moods, instruments and Discogs styles top 5
   by mean score; `styles_unsure` when the top style is below 0.12; embedding = mean of
   the clips' embeddings; spread = mean cosine distance from it. Status `ok` with two
   clips or more; `too_few_clips` with one (its track and features, no embedding) or
   none; `no_identity` only when the artist has neither a Deezer id nor top tracks.
   The body is checked against the server's rules before it is sent.

## Build and test

```sh
export PATH=/nix/var/nix/profiles/default/bin:$PATH
# The package (unit tests run in the build):
cd ~/project/app_deploy && nix build --impure --expr '
  let f = builtins.getFlake (toString ./.); p = f.nixosConfigurations.apps-1.pkgs;
  in p.callPackage '"$HOME"'/project/sxsw-mcp/sound/package.nix {
       essentia = p.callPackage ./pkgs/essentia/package.nix {}; }'
# Or a dev build with the parity test (needs the trial's clips and the models):
cmake -S sound -B build -G Ninja -DSOUND_TRIAL_DIR=<trial folder> -DSOUND_MODELS_DIR=<models>
cmake --build build && (cd build && ctest --output-on-failure)
```

The dev build needs pkg-config, cmake, ninja, the fleet's essentia, onnxruntime, curl
and nlohmann_json in a nix shell. `unit` covers folding, the title filter, Deezer's
list, the iTunes identity rule (another artist refused), the summary and the body
rules. `fixtures` (needs the models) checks a 120 BPM click track and an A minor
chord, made in memory. `parity` runs `sxsw-sound files` on the trial clips (`SOUND_PARITY_CLIPS`,
default 12 spread over artists; 0 = all) and compares with the trial's `clips.jsonl`;
it is skipped when the trial folder isn't given.

**Parity (2026-12-23, all 110 trial clips)**: patches and key/scale equal on every
clip; cosine of styles >= 0.99998 and of embeddings >= 0.99986; LUFS within 0.044;
BPM within 0.01 on 107 clips and within 0.13 (the same BPM rounded) on the other
three. The drift is the decoder: the trial's Python wheel bundles FFmpeg 2.8.12, the
fleet's Essentia uses FFmpeg 9.0.2, whose MP3 decoder gives slightly different
samples, which moves RhythmExtractor's estimate by up to a tenth of a BPM on a few
clips. The test accepts BPM within 0.01, or the same rounded BPM within 0.2.

**Cost**: 10 clips in 7.4 s on one core (about 0.7 s a clip after model loading),
peak RSS 292 MB.

## essentia_smoke.cpp

The Essentia packaging bead's check: runs the same algorithms on files and prints
one line per clip. Build: `g++ -std=c++23 -O2 essentia_smoke.cpp $(pkg-config
--cflags --libs essentia)` in a shell with pkg-config and the fleet's essentia.
Essentia is AGPL-3.0-or-later.
