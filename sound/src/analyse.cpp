#include "analyse.h"

#include <essentia/algorithmfactory.h>
#include <essentia/essentia.h>
#include <onnxruntime_cxx_api.h>

#include <cmath>
#include <cstdlib>
#include <fstream>
#include <stdexcept>

#ifndef SXSW_ESSENTIA_REV
#define SXSW_ESSENTIA_REV "df27f94"
#endif

namespace sxsw {

using essentia::Real;
using essentia::StereoSample;
using essentia::standard::Algorithm;
using essentia::standard::AlgorithmFactory;
using json = nlohmann::json;

std::string modelSet() { return std::string("effnet-bsdynamic-1/heads-1/essentia-2.1b6-") + SXSW_ESSENTIA_REV; }

std::filesystem::path modelsDir(const std::string& flag) {
  if (!flag.empty()) return flag;
  if (const char* e = std::getenv("SXSW_SOUND_MODELS"); e && *e) return e;
  return {};
}

namespace {

constexpr int kPatchFrames = 128;
constexpr int kPatchHop = 62;
constexpr int kBands = 96;

using Algo = std::unique_ptr<Algorithm>;

Algo make(const std::string& name, const essentia::ParameterMap& params = {}) {
  Algo a(AlgorithmFactory::create(name));
  if (!params.empty()) a->configure(params);
  return a;
}

std::vector<Real> load(const std::string& path, Real rate, int quality) {
  essentia::ParameterMap p;
  p.add("filename", path);
  p.add("sampleRate", rate);
  p.add("resampleQuality", quality);
  auto loader = make("MonoLoader", p);
  std::vector<Real> audio;
  loader->output("audio").set(audio);
  loader->compute();
  return audio;
}

std::vector<std::string> readClasses(const std::filesystem::path& file) {
  std::ifstream in(file);
  if (!in) throw std::runtime_error("cannot read " + file.string());
  return json::parse(in).at("classes").get<std::vector<std::string>>();
}

// One ONNX model with its first input's name and its output names.
struct Model {
  Ort::Session session{nullptr};
  std::string input;
  std::vector<std::string> outputs;

  Model(Ort::Env& env, const Ort::SessionOptions& opts, const std::filesystem::path& file)
      : session(env, file.c_str(), opts) {
    Ort::AllocatorWithDefaultOptions alloc;
    input = session.GetInputNameAllocated(0, alloc).get();
    for (size_t i = 0; i < session.GetOutputCount(); ++i)
      outputs.emplace_back(session.GetOutputNameAllocated(i, alloc).get());
  }

  // run on x (n, d...) and return the outputs named (all when names is empty).
  std::vector<Ort::Value> run(std::span<float> x, std::span<const int64_t> shape,
                              const std::vector<std::string>& names) {
    auto mem = Ort::MemoryInfo::CreateCpu(OrtArenaAllocator, OrtMemTypeDefault);
    Ort::Value in = Ort::Value::CreateTensor<float>(mem, x.data(), x.size(), shape.data(), shape.size());
    const char* inName = input.c_str();
    std::vector<const char*> outNames;
    for (auto& n : names) outNames.push_back(n.c_str());
    return session.Run(Ort::RunOptions{nullptr}, &inName, &in, 1, outNames.data(), outNames.size());
  }
};

// Mean over the first axis of a (n, c) tensor, accumulated in double.
std::vector<float> meanRows(const Ort::Value& v) {
  auto shape = v.GetTensorTypeAndShapeInfo().GetShape();
  if (shape.size() != 2) throw std::runtime_error("model output: want 2 dimensions");
  auto n = static_cast<size_t>(shape[0]), c = static_cast<size_t>(shape[1]);
  const float* p = v.GetTensorData<float>();
  std::vector<double> acc(c, 0.0);
  for (size_t i = 0; i < n; ++i)
    for (size_t j = 0; j < c; ++j) acc[j] += p[i * c + j];
  std::vector<float> out(c);
  for (size_t j = 0; j < c; ++j) out[j] = static_cast<float>(acc[j] / static_cast<double>(n));
  return out;
}

}  // namespace

struct Analyser::Impl {
  Ort::Env env{ORT_LOGGING_LEVEL_ERROR, "sxsw-sound"};
  Ort::SessionOptions opts;
  std::unique_ptr<Model> effnet, danceability, voice, approachability, engagement, moods, instruments;
  std::string activationsName = "activations", embeddingsName = "embeddings";
  Classes classes;

  explicit Impl(const std::filesystem::path& dir) {
    if (dir.empty()) throw std::runtime_error("no models directory: pass --models DIR or set SXSW_SOUND_MODELS");
    opts.SetIntraOpNumThreads(1);
    opts.SetInterOpNumThreads(1);
    opts.SetExecutionMode(ExecutionMode::ORT_SEQUENTIAL);
    auto onnx = [&](const char* name) {
      return std::make_unique<Model>(env, opts, dir / (std::string(name) + ".onnx"));
    };
    effnet = onnx(ModelFiles::effnet);
    danceability = onnx(ModelFiles::danceability);
    voice = onnx(ModelFiles::voice);
    approachability = onnx(ModelFiles::approachability);
    engagement = onnx(ModelFiles::engagement);
    moods = onnx(ModelFiles::moods);
    instruments = onnx(ModelFiles::instruments);
    auto has = [&](const std::string& n) {
      return std::find(effnet->outputs.begin(), effnet->outputs.end(), n) != effnet->outputs.end();
    };
    if (!has(activationsName) || !has(embeddingsName))
      throw std::runtime_error("effnet: want outputs activations and embeddings");
    classes.styles = readClasses(dir / (std::string(ModelFiles::effnet) + ".json"));
    classes.moods = readClasses(dir / (std::string(ModelFiles::moods) + ".json"));
    classes.instruments = readClasses(dir / (std::string(ModelFiles::instruments) + ".json"));
  }
};

Analyser::Analyser(const std::filesystem::path& dir) {
  if (!essentia::isInitialized()) {
    essentia::init();
    essentia::infoLevelActive = false;
    essentia::warningLevelActive = false;
  }
  impl_ = std::make_unique<Impl>(dir);
}

Analyser::~Analyser() = default;

const Classes& Analyser::classes() const { return impl_->classes; }

std::optional<ClipFeatures> Analyser::analyse(const std::string& path) {
  ClipFeatures f;

  // Mel bands at 16 kHz, as TensorflowPredictEffnetDiscogs feeds them.
  std::vector<float> frames;  // (T, 96)
  size_t nFrames = 0;
  {
    std::vector<Real> a16 = load(path, 16000, 4);
    f.seconds = static_cast<double>(a16.size()) / 16000.0;
    essentia::ParameterMap fc;
    fc.add("frameSize", 512);
    fc.add("hopSize", 256);
    fc.add("startFromZero", true);
    fc.add("validFrameThresholdRatio", Real(1));
    auto cutter = make("FrameCutter", fc);
    auto mel = make("TensorflowInputMusiCNN");
    std::vector<Real> frame, bands;
    cutter->input("signal").set(a16);
    cutter->output("frame").set(frame);
    mel->input("frame").set(frame);
    mel->output("bands").set(bands);
    for (;;) {
      cutter->compute();
      if (frame.empty()) break;
      mel->compute();
      if (bands.size() != kBands) throw std::runtime_error("mel: want 96 bands");
      frames.insert(frames.end(), bands.begin(), bands.end());
      ++nFrames;
    }
  }
  if (nFrames < kPatchFrames) return std::nullopt;
  const size_t nPatches = (nFrames - kPatchFrames) / kPatchHop + 1;
  f.patches = static_cast<int>(nPatches);
  std::vector<float> x(nPatches * kPatchFrames * kBands);
  for (size_t p = 0; p < nPatches; ++p)
    std::copy_n(frames.begin() + static_cast<ptrdiff_t>(p * kPatchHop * kBands), kPatchFrames * kBands,
                x.begin() + static_cast<ptrdiff_t>(p * kPatchFrames * kBands));
  frames.clear();
  frames.shrink_to_fit();

  auto& m = *impl_;
  const int64_t shape[] = {static_cast<int64_t>(nPatches), kPatchFrames, kBands};
  auto outs = m.effnet->run(x, shape, {m.activationsName, m.embeddingsName});
  f.styles = meanRows(outs[0]);
  f.embedding = meanRows(outs[1]);

  // Heads on the per-patch embeddings, then the mean of their first output.
  auto embShape = outs[1].GetTensorTypeAndShapeInfo().GetShape();
  std::span<float> emb(outs[1].GetTensorMutableData<float>(),
                       static_cast<size_t>(embShape[0] * embShape[1]));
  auto head = [&](Model& h) {
    auto r = h.run(emb, embShape, {h.outputs.at(0)});
    return meanRows(r[0]);
  };
  f.danceability = head(*m.danceability).at(0);
  f.voice = head(*m.voice).at(1);
  f.approachability = head(*m.approachability).at(1);
  f.engagement = head(*m.engagement).at(1);
  f.moods = head(*m.moods);
  f.instruments = head(*m.instruments);
  outs.clear();
  x.clear();
  x.shrink_to_fit();

  // Tempo, key and loudness at 44.1 kHz.
  std::vector<Real> a44 = load(path, 44100, 1);

  essentia::ParameterMap rp;
  rp.add("method", "multifeature");
  auto rhythm = make("RhythmExtractor2013", rp);
  Real bpm = 0, conf = 0;
  std::vector<Real> ticks, estimates, intervals;
  rhythm->input("signal").set(a44);
  rhythm->output("bpm").set(bpm);
  rhythm->output("ticks").set(ticks);
  rhythm->output("confidence").set(conf);
  rhythm->output("estimates").set(estimates);
  rhythm->output("bpmIntervals").set(intervals);
  rhythm->compute();
  f.bpm = bpm;
  f.bpmConf = conf;

  essentia::ParameterMap kp;
  kp.add("profileType", "edma");
  auto keyx = make("KeyExtractor", kp);
  Real strength = 0;
  keyx->input("audio").set(a44);
  keyx->output("key").set(f.key);
  keyx->output("scale").set(f.scale);
  keyx->output("strength").set(strength);
  keyx->compute();
  f.keyStrength = strength;

  std::vector<StereoSample> stereo;
  {
    auto mux = make("StereoMuxer");
    mux->input("left").set(a44);
    mux->input("right").set(a44);
    mux->output("audio").set(stereo);
    mux->compute();
  }
  a44.clear();
  a44.shrink_to_fit();
  essentia::ParameterMap lp;
  lp.add("sampleRate", Real(44100));
  auto loud = make("LoudnessEBUR128", lp);
  std::vector<Real> momentary, shortTerm;
  Real integrated = 0, range = 0;
  loud->input("signal").set(stereo);
  loud->output("momentaryLoudness").set(momentary);
  loud->output("shortTermLoudness").set(shortTerm);
  loud->output("integratedLoudness").set(integrated);
  loud->output("loudnessRange").set(range);
  loud->compute();
  f.lufs = integrated;
  f.lra = range;
  return f;
}

json clipJSON(const std::string& name, const ClipFeatures& f) {
  return json{{"path", name},
              {"patches", f.patches},
              {"seconds", f.seconds},
              {"styles", f.styles},
              {"embedding", f.embedding},
              {"danceability", f.danceability},
              {"voice", f.voice},
              {"approachability", f.approachability},
              {"engagement", f.engagement},
              {"moods", f.moods},
              {"instruments", f.instruments},
              {"bpm", f.bpm},
              {"bpm_conf", f.bpmConf},
              {"key", f.key},
              {"scale", f.scale},
              {"key_strength", f.keyStrength},
              {"lufs", f.lufs},
              {"lra", f.lra}};
}

}  // namespace sxsw
