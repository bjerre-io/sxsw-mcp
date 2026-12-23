// Smoke test for the Essentia library packaged in the fleet repo
// (app_deploy pkgs/essentia): runs the algorithms the sxsw-sound worker uses on
// clips, the same way the Python trial did (changes/sound-analysis.md):
//
//   * 16 kHz mono (resampleQuality 4) -> FrameCutter 512/256 -> TensorflowInputMusiCNN
//     (96 mel bands per frame, the effnet input)
//   * 44.1 kHz mono -> RhythmExtractor2013 (multifeature), KeyExtractor (edma)
//   * the mono signal duplicated to stereo -> LoudnessEBUR128 (44.1 kHz)
//
// Prints one tab-separated line per clip. Build and run: see README.md.
#include <essentia/algorithmfactory.h>
#include <essentia/essentia.h>
#include <essentia/pool.h>

#include <cstdio>
#include <memory>
#include <numeric>
#include <print>
#include <string>
#include <vector>

using namespace essentia;
using namespace essentia::standard;
using std::string;
using std::vector;

namespace {

using Algo = std::unique_ptr<Algorithm>;

Algo make(const string& name, const ParameterMap& params = {}) {
  Algo a(AlgorithmFactory::create(name));
  if (!params.empty()) a->configure(params);
  return a;
}

vector<Real> load(const string& path, Real rate, int quality) {
  ParameterMap p;
  p.add("filename", path);
  p.add("sampleRate", rate);
  p.add("resampleQuality", quality);
  auto loader = make("MonoLoader", p);
  vector<Real> audio;
  loader->output("audio").set(audio);
  loader->compute();
  return audio;
}

void analyse(const string& path) {
  // Mel input for the models.
  vector<Real> a16 = load(path, 16000, 4);
  ParameterMap fc;
  fc.add("frameSize", 512);
  fc.add("hopSize", 256);
  fc.add("startFromZero", true);
  fc.add("validFrameThresholdRatio", Real(1));
  auto cutter = make("FrameCutter", fc);
  auto mel = make("TensorflowInputMusiCNN");
  vector<Real> frame, bands;
  cutter->input("signal").set(a16);
  cutter->output("frame").set(frame);
  mel->input("frame").set(frame);
  mel->output("bands").set(bands);
  size_t nFrames = 0;
  size_t nBands = 0;
  double melSum = 0;
  for (;;) {
    cutter->compute();
    if (frame.empty()) break;
    mel->compute();
    nBands = bands.size();
    melSum += std::accumulate(bands.begin(), bands.end(), 0.0);
    ++nFrames;
  }
  size_t patches = nFrames >= 128 ? (nFrames - 128) / 62 + 1 : 0;

  // Tempo, key, loudness at 44.1 kHz.
  vector<Real> a44 = load(path, 44100, 1);

  ParameterMap rp;
  rp.add("method", "multifeature");
  auto rhythm = make("RhythmExtractor2013", rp);
  Real bpm, conf;
  vector<Real> ticks, estimates, intervals;
  rhythm->input("signal").set(a44);
  rhythm->output("bpm").set(bpm);
  rhythm->output("ticks").set(ticks);
  rhythm->output("confidence").set(conf);
  rhythm->output("estimates").set(estimates);
  rhythm->output("bpmIntervals").set(intervals);
  rhythm->compute();

  ParameterMap kp;
  kp.add("profileType", "edma");
  auto keyx = make("KeyExtractor", kp);
  string key, scale;
  Real strength;
  keyx->input("audio").set(a44);
  keyx->output("key").set(key);
  keyx->output("scale").set(scale);
  keyx->output("strength").set(strength);
  keyx->compute();

  auto mux = make("StereoMuxer");
  vector<StereoSample> stereo;
  mux->input("left").set(a44);
  mux->input("right").set(a44);
  mux->output("audio").set(stereo);
  mux->compute();

  ParameterMap lp;
  lp.add("sampleRate", Real(44100));
  auto loud = make("LoudnessEBUR128", lp);
  vector<Real> momentary, shortTerm;
  Real integrated, range;
  loud->input("signal").set(stereo);
  loud->output("momentaryLoudness").set(momentary);
  loud->output("shortTermLoudness").set(shortTerm);
  loud->output("integratedLoudness").set(integrated);
  loud->output("loudnessRange").set(range);
  loud->compute();

  std::println("{}\tseconds={:.3f}\tmel_frames={}\tmel_bands={}\tpatches={}\tmel_mean={:.5f}"
               "\tbpm={:.3f}\tbpm_conf={:.3f}\tkey={} {}\tkey_strength={:.3f}\tlufs={:.3f}\tlra={:.3f}",
               path, a16.size() / 16000.0, nFrames, nBands, patches,
               nFrames ? melSum / double(nFrames * nBands) : 0.0, bpm, conf, key, scale, strength,
               integrated, range);
}

}  // namespace

int main(int argc, char** argv) {
  if (argc < 2) {
    std::println(stderr, "usage: {} clip.mp3 [clip.mp3 ...]", argv[0]);
    return 2;
  }
  essentia::init();
  essentia::infoLevelActive = false;
  essentia::warningLevelActive = false;
  int rc = 0;
  for (int i = 1; i < argc; ++i) {
    try {
      analyse(argv[i]);
    } catch (const std::exception& e) {
      std::println(stderr, "{}: {}", argv[i], e.what());
      rc = 1;
    }
  }
  essentia::shutdown();
  return rc;
}
