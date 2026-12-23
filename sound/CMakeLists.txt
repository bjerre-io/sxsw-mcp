cmake_minimum_required(VERSION 3.25)
project(sxsw-sound VERSION 0.1.0 LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 23)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)
if(NOT CMAKE_BUILD_TYPE)
  set(CMAKE_BUILD_TYPE Release)
endif()

# The Essentia revision, for the model_set string (package.nix passes its src.rev).
set(ESSENTIA_REV "df27f94" CACHE STRING "Essentia git revision (short) in model_set")
# Parity test inputs: the trial's clips, clips.jsonl and the models; skipped when absent.
set(SOUND_TRIAL_DIR "$ENV{SXSW_SOUND_TRIAL}" CACHE PATH "Trial folder (clips/, trial/clips.jsonl)")
set(SOUND_MODELS_DIR "$ENV{SXSW_SOUND_MODELS}" CACHE PATH "Models folder (ONNX + JSON)")
set(SOUND_PARITY_CLIPS 12 CACHE STRING "Clips the parity test takes (0 = all)")

find_package(PkgConfig REQUIRED)
pkg_check_modules(ESSENTIA REQUIRED IMPORTED_TARGET essentia)
pkg_check_modules(ORT REQUIRED IMPORTED_TARGET libonnxruntime)
find_package(CURL REQUIRED)
find_package(nlohmann_json 3 REQUIRED)

add_compile_options(-Wall -Wextra)

# Logic without Essentia or ONNX (unit-tested on its own).
add_library(sound_core STATIC src/text.cpp src/clips.cpp src/summary.cpp src/http.cpp)
target_include_directories(sound_core PUBLIC src)
target_link_libraries(sound_core PUBLIC nlohmann_json::nlohmann_json CURL::libcurl)

add_library(sound_analyse STATIC src/analyse.cpp src/memfd.cpp)
target_include_directories(sound_analyse PUBLIC src)
target_compile_definitions(sound_analyse PRIVATE SXSW_ESSENTIA_REV="${ESSENTIA_REV}")
target_link_libraries(sound_analyse PUBLIC PkgConfig::ESSENTIA PkgConfig::ORT nlohmann_json::nlohmann_json)

add_executable(sxsw-sound src/main.cpp src/worker.cpp)
target_link_libraries(sxsw-sound PRIVATE sound_core sound_analyse)
install(TARGETS sxsw-sound RUNTIME DESTINATION bin)

include(CTest)
if(BUILD_TESTING)
  add_executable(sound_unit tests/unit.cpp)
  # summary.h includes analyse.h (types only): headers from Essentia/ONNX not needed.
  target_link_libraries(sound_unit PRIVATE sound_core)
  add_test(NAME unit COMMAND sound_unit)

  add_executable(sound_fixtures tests/fixtures.cpp)
  target_link_libraries(sound_fixtures PRIVATE sound_analyse)
  if(SOUND_MODELS_DIR AND EXISTS "${SOUND_MODELS_DIR}/discogs-effnet-bsdynamic-1.onnx")
    add_test(NAME fixtures COMMAND sound_fixtures ${SOUND_MODELS_DIR})
  else()
    message(STATUS "fixtures test skipped: set SXSW_SOUND_MODELS")
  endif()

  add_executable(sound_parity tests/parity.cpp)
  target_link_libraries(sound_parity PRIVATE nlohmann_json::nlohmann_json)
  if(SOUND_TRIAL_DIR AND SOUND_MODELS_DIR AND EXISTS "${SOUND_TRIAL_DIR}/trial/clips.jsonl")
    add_test(NAME parity
             COMMAND ${CMAKE_COMMAND} -DSOUND=$<TARGET_FILE:sxsw-sound> -DPARITY=$<TARGET_FILE:sound_parity>
                     -DCLIPS=${SOUND_TRIAL_DIR}/clips -DTRIAL=${SOUND_TRIAL_DIR}/trial/clips.jsonl
                     -DMODELS=${SOUND_MODELS_DIR} -DOUT=${CMAKE_BINARY_DIR}/parity.jsonl
                     -DCOUNT=${SOUND_PARITY_CLIPS} -P ${CMAKE_SOURCE_DIR}/tests/parity.cmake)
    set_tests_properties(parity PROPERTIES TIMEOUT 1800)
  else()
    message(STATUS "parity test skipped: set SXSW_SOUND_TRIAL and SXSW_SOUND_MODELS")
  endif()
endif()
