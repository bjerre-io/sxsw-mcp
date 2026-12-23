// Audio bytes in an anonymous memory file (memfd_create), so Essentia's loaders,
// which take a file name, read them as /proc/self/fd/N and nothing touches a disk.
#pragma once

#include <string>
#include <string_view>

namespace sxsw {

class MemFile {
 public:
  explicit MemFile(std::string_view bytes);  // throws on failure
  ~MemFile();
  MemFile(const MemFile&) = delete;
  MemFile& operator=(const MemFile&) = delete;

  // path: /proc/self/fd/N, for MonoLoader's filename.
  const std::string& path() const { return path_; }

 private:
  int fd_ = -1;
  std::string path_;
};

}  // namespace sxsw
