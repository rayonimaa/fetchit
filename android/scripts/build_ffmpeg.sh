#!/usr/bin/env bash
set -euo pipefail

# Builds minimal API-21 shared FFmpeg + FFprobe (LGPLv2.1+ with libmp3lame + libopus + zlib)
# for a single Android ABI into <cache_dir>/ffmpeg-<ver>/<abi>/ and caches by build stamp.
# Usage: build_ffmpeg.sh <abi> [cache_dir] [ndk_root]

ABI="${1:?usage: build_ffmpeg.sh <abi> [cache_dir] [ndk_root]}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ANDROID_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
CACHE_DIR="${2:-$ANDROID_DIR/.runtime-cache}"
NDK_ROOT="${3:-${ANDROID_NDK_HOME:-${ANDROID_NDK_ROOT:-}}}"

FFMPEG_VER="7.1.1"
LAME_VER="3.100"
OPUS_VER="1.5.2"
API_LEVEL="21"

case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*)
    IS_WIN=1
    EXE=".exe"
    to_host_path() { cygpath -m "$1"; }
    CACHE_DIR="$(cygpath -u "$CACHE_DIR")"
    [ -n "$NDK_ROOT" ] && NDK_ROOT="$(cygpath -u "$NDK_ROOT")"
    ;;
  *)
    IS_WIN=0
    EXE=""
    to_host_path() { printf '%s' "$1"; }
    ;;
esac

if [ -z "$NDK_ROOT" ]; then
  SDK_DIR=""
  for cand in "${ANDROID_HOME:-}" "${ANDROID_SDK_ROOT:-}"; do
    [ "$IS_WIN" = "1" ] && [ -n "$cand" ] && cand="$(cygpath -u "$cand")"
    if [ -n "$cand" ] && [ -d "$cand/ndk" ]; then
      SDK_DIR="$cand"
      break
    fi
  done
  if [ -z "$SDK_DIR" ] && [ -f "$ANDROID_DIR/local.properties" ]; then
    prop_line="$(grep -E '^sdk\.dir=' "$ANDROID_DIR/local.properties" | head -n1 || true)"
    if [ -n "$prop_line" ]; then
      cand="${prop_line#sdk.dir=}"
      cand="${cand//\\\\/\\}"
      cand="${cand//\\:/:}"
      cand="${cand//$'\r'/}"
      [ "$IS_WIN" = "1" ] && [ -n "$cand" ] && cand="$(cygpath -u "$cand")"
      [ -d "$cand/ndk" ] && SDK_DIR="$cand"
    fi
  fi
  if [ -n "$SDK_DIR" ] && [ -d "$SDK_DIR/ndk" ]; then
    NDK_VER="$(ls -1 "$SDK_DIR/ndk" | sort | tail -n1 || true)"
    [ -n "$NDK_VER" ] && NDK_ROOT="$SDK_DIR/ndk/$NDK_VER"
  fi
fi
if [ -z "$NDK_ROOT" ] || [ ! -d "$NDK_ROOT/toolchains/llvm/prebuilt" ]; then
  echo "error: Android NDK not found; set ANDROID_NDK_HOME or ANDROID_HOME" >&2
  exit 1
fi

if [ "$IS_WIN" = "1" ]; then
  MAKE_BIN="$(find "$NDK_ROOT/prebuilt" -maxdepth 3 -name 'make.exe' | head -n1 || true)"
  [ -n "$MAKE_BIN" ] || { echo "error: NDK make.exe not found under $NDK_ROOT/prebuilt" >&2; exit 1; }
else
  MAKE_BIN="make"
fi

NDK_HOST_DIR="$(find "$NDK_ROOT/toolchains/llvm/prebuilt" -mindepth 1 -maxdepth 1 -type d | head -n1)"
NDK_BIN="$NDK_HOST_DIR/bin"
CLANG_BIN="$NDK_BIN/clang$EXE"
CLANGXX_BIN="$NDK_BIN/clang++$EXE"
AR_BIN="$NDK_BIN/llvm-ar$EXE"
RANLIB_BIN="$NDK_BIN/llvm-ranlib$EXE"
STRIP_BIN="$NDK_BIN/llvm-strip$EXE"
NM_BIN="$NDK_BIN/llvm-nm$EXE"
READELF_BIN="$NDK_BIN/llvm-readelf$EXE"

case "$ABI" in
  arm64-v8a)
    CLANG_TARGET="aarch64-linux-android${API_LEVEL}"
    FF_ARCH="aarch64"
    FF_EXTRA_ARGS=("--extra-ldflags-page=-Wl,-z,max-page-size=16384")
    ;;
  armeabi-v7a)
    CLANG_TARGET="armv7a-linux-androideabi${API_LEVEL}"
    FF_ARCH="arm"
    FF_EXTRA_ARGS=("--cpu=armv7-a" "--extra-ldflags-page=")
    ;;
  x86_64)
    CLANG_TARGET="x86_64-linux-android${API_LEVEL}"
    FF_ARCH="x86_64"
    FF_EXTRA_ARGS=("--disable-x86asm" "--extra-ldflags-page=-Wl,-z,max-page-size=16384")
    ;;
  x86)
    CLANG_TARGET="i686-linux-android${API_LEVEL}"
    FF_ARCH="x86"
    # Avoid x86 PIC register pressure and DT_TEXTREL rejected by Android API 21+/23+ Bionic linker.
    FF_EXTRA_ARGS=("--disable-asm" "--extra-ldflags-page=")
    ;;
  *)
    echo "error: unsupported ABI '$ABI'" >&2
    exit 1
    ;;
esac

PAGE_LDFLAG=""
FF_ARCH_FLAGS=()
for arg in "${FF_EXTRA_ARGS[@]}"; do
  case "$arg" in
    --extra-ldflags-page=*) PAGE_LDFLAG="${arg#--extra-ldflags-page=}" ;;
    *) FF_ARCH_FLAGS+=("$arg") ;;
  esac
done

SRC_CACHE="$CACHE_DIR/src"
OUT_DIR="$CACHE_DIR/ffmpeg-$FFMPEG_VER/$ABI"
STAMP_FILE="$OUT_DIR/.build-stamp"
BUILD_STAMP="ffmpeg=${FFMPEG_VER};lame=${LAME_VER};opus=${OPUS_VER};api=${API_LEVEL};abi=${ABI};shared=1;v2"
REQUIRED_FILES=(
  "libffmpeg.so"
  "libffprobe.so"
  "libavcodec.so"
  "libavfilter.so"
  "libavformat.so"
  "libavutil.so"
  "libswresample.so"
  "libswscale.so"
)

if [ -f "$STAMP_FILE" ] && [ "$(cat "$STAMP_FILE" 2>/dev/null || true)" = "$BUILD_STAMP" ]; then
  ALL_OK=1
  for f in "${REQUIRED_FILES[@]}"; do
    [ -s "$OUT_DIR/$f" ] || { ALL_OK=0; break; }
  done
  if [ "$ALL_OK" = "1" ]; then
    echo "Using cached minimal FFmpeg $FFMPEG_VER for $ABI ($OUT_DIR)"
    exit 0
  fi
fi

for f in "lame-${LAME_VER}.tar.gz" "opus-${OPUS_VER}.tar.gz" "ffmpeg-${FFMPEG_VER}.tar.xz"; do
  [ -s "$SRC_CACHE/$f" ] || { echo "error: missing source archive $SRC_CACHE/$f" >&2; exit 1; }
done

WORK="$CACHE_DIR/ffmpeg-work-$ABI"
rm -rf "$WORK"
mkdir -p "$WORK/src" "$WORK/prefix" "$WORK/bin" "$WORK/tmp" "$WORK/lame-obj" "$WORK/opus-build" "$OUT_DIR"

WORK_M="$(to_host_path "$WORK")"
PREFIX_M="$(to_host_path "$WORK/prefix")"
NDK_ROOT_M="$(to_host_path "$NDK_ROOT")"
NDK_BIN_M="$(to_host_path "$NDK_BIN")"
export TMPDIR="$WORK_M/tmp"
export TEMP="$WORK_M/tmp"
export TMP="$WORK_M/tmp"

echo "Extracting FFmpeg/LAME/Opus sources for $ABI..."
tar -xzf "$SRC_CACHE/lame-${LAME_VER}.tar.gz" -C "$WORK/src"
tar -xzf "$SRC_CACHE/opus-${OPUS_VER}.tar.gz" -C "$WORK/src"
tar -xJf "$SRC_CACHE/ffmpeg-${FFMPEG_VER}.tar.xz" -C "$WORK/src"

# 1. Build static libmp3lame.a directly with NDK clang
LAME_SRC="$WORK/src/lame-${LAME_VER}"
cat > "$WORK/lame-obj/config.h" << 'EOF'
#define HAVE_LIMITS_H 1
#define HAVE_STDINT_H 1
#define HAVE_INTTYPES_H 1
#define HAVE_ERRNO_H 1
#define HAVE_FCNTL_H 1
#define HAVE_SYS_TYPES_H 1
#define HAVE_MEMCPY 1
#define STDC_HEADERS 1
#define TAKEHIRO_IEEE754_HACK 1
#define USE_FAST_LOG 1
#define SIZEOF_SHORT 2
#define SIZEOF_INT 4
#ifdef __LP64__
#define SIZEOF_LONG 8
#else
#define SIZEOF_LONG 4
#endif
#define SIZEOF_LONG_LONG 8
#define SIZEOF_FLOAT 4
#define SIZEOF_DOUBLE 8
typedef float ieee754_float32_t;
typedef double ieee754_float64_t;
EOF

echo "Building libmp3lame $LAME_VER ($ABI)..."
LAME_OBJ_M="$WORK_M/lame-obj"
LAME_SRC_M="$(to_host_path "$LAME_SRC")"
LAME_OBJS=()
for cfile in "$LAME_SRC/libmp3lame"/*.c "$LAME_SRC/mpglib"/*.c; do
  [ -f "$cfile" ] || continue
  base="$(basename "${cfile%.c}")"
  obj_m="$LAME_OBJ_M/${base}.o"
  "$CLANG_BIN" "--target=$CLANG_TARGET" -Os -fPIC -DHAVE_CONFIG_H -DNDEBUG -DSTDC_HEADERS \
    -I"$LAME_OBJ_M" -I"$LAME_SRC_M/include" -I"$LAME_SRC_M/libmp3lame" -I"$LAME_SRC_M/mpglib" \
    -c "$(to_host_path "$cfile")" -o "$obj_m"
  LAME_OBJS+=("$obj_m")
done
mkdir -p "$WORK/prefix/lib" "$WORK/prefix/include/lame"
"$AR_BIN" rcs "$PREFIX_M/lib/libmp3lame.a" "${LAME_OBJS[@]}"
cp -f "$LAME_SRC/include/lame.h" "$WORK/prefix/include/lame/lame.h"

# 2. Build static libopus.a via NDK CMake toolchain
echo "Building libopus $OPUS_VER ($ABI)..."
CMAKE_GEN=()
if command -v ninja >/dev/null 2>&1; then
  CMAKE_GEN=(-G Ninja)
fi
cmake -S "$WORK_M/src/opus-${OPUS_VER}" -B "$WORK_M/opus-build" "${CMAKE_GEN[@]}" \
  -DCMAKE_TOOLCHAIN_FILE="$NDK_ROOT_M/build/cmake/android.toolchain.cmake" \
  -DANDROID_ABI="$ABI" \
  -DANDROID_PLATFORM="android-${API_LEVEL}" \
  -DANDROID_STL=none \
  -DCMAKE_BUILD_TYPE=Release \
  -DCMAKE_C_FLAGS="-Os -fPIC" \
  -DBUILD_SHARED_LIBS=OFF \
  -DOPUS_BUILD_SHARED_LIBRARY=OFF \
  -DOPUS_BUILD_PROGRAMS=OFF \
  -DOPUS_BUILD_TESTING=OFF \
  -DCMAKE_INSTALL_PREFIX="$PREFIX_M" >/dev/null
cmake --build "$WORK_M/opus-build" --parallel "$(nproc)" >/dev/null
cmake --install "$WORK_M/opus-build" >/dev/null

# 3. Minimal pkg-config shim for FFmpeg configure (reads PREFIX_M/lib/pkgconfig/opus.pc)
cat > "$WORK/bin/pkg-config" << EOF
#!/usr/bin/env sh
case "\$*" in
  --version) echo "0.29.2"; exit 0 ;;
  --exists*) echo "\$*" | grep -q "opus" && exit 0; exit 1 ;;
  --modversion*) echo "\$*" | grep -q "opus" && { echo "${OPUS_VER}"; exit 0; }; exit 1 ;;
  --cflags*) echo "\$*" | grep -q "opus" && { echo "-I${PREFIX_M}/include/opus"; exit 0; }; exit 1 ;;
  --libs*) echo "\$*" | grep -q "opus" && { echo "-L${PREFIX_M}/lib -lopus -lm"; exit 0; }; exit 1 ;;
  *) exit 1 ;;
esac
EOF
chmod +x "$WORK/bin/pkg-config"
export PATH="$WORK/bin:$PATH"

# 4. Configure and build minimal shared FFmpeg + FFprobe
FF_SRC="$WORK/src/ffmpeg-${FFMPEG_VER}"
cd "$FF_SRC"

# Use GNU Make 4.x $(file >...) response files on Windows to avoid 32KB CreateProcess command limit.
if [ "$IS_WIN" = "1" ]; then
  PY_BIN="$(command -v python3 || command -v python || true)"
  [ -n "$PY_BIN" ] || { echo "error: python3/python required on Windows to patch library.mak" >&2; exit 1; }
  "$PY_BIN" -I - ffbuild/library.mak << 'EOF'
import sys
p = sys.argv[1]
txt = open(p, 'r', encoding='utf-8').read()
old_sh = '\t$$(LD) $(SHFLAGS) $(LDFLAGS) $(LDSOFLAGS) $$(LD_O) $$(filter %.o,$$^) $(FFEXTRALIBS)'
new_sh = '\t$$(file >$$(@D)/sh_$$(@F).rsp,$$(filter %.o,$$^))\n\t$$(LD) $(SHFLAGS) $(LDFLAGS) $(LDSOFLAGS) $$(LD_O) @$$(@D)/sh_$$(@F).rsp $(FFEXTRALIBS)'
old_ar = '\t$(AR) $(ARFLAGS) $(AR_O) $^'
new_ar = '\t$(file >$(@D)/ar_$(@F).rsp,$^)\n\t$(AR) $(ARFLAGS) $(AR_O) @$(@D)/ar_$(@F).rsp'
assert old_sh in txt and old_ar in txt, 'unexpected ffbuild/library.mak template'
open(p, 'w', encoding='utf-8', newline='\n').write(txt.replace(old_sh, new_sh).replace(old_ar, new_ar))
EOF
fi

echo "Configuring minimal shared FFmpeg $FFMPEG_VER ($ABI)..."
./configure \
  --prefix="$PREFIX_M" \
  --target-os=android --arch="$FF_ARCH" "${FF_ARCH_FLAGS[@]}" \
  --enable-cross-compile \
  --cc="$NDK_BIN_M/clang$EXE --target=$CLANG_TARGET" \
  --cxx="$NDK_BIN_M/clang++$EXE --target=$CLANG_TARGET" \
  --ar="$NDK_BIN_M/llvm-ar$EXE" \
  --ranlib="$NDK_BIN_M/llvm-ranlib$EXE" \
  --strip="$NDK_BIN_M/llvm-strip$EXE" \
  --nm="$NDK_BIN_M/llvm-nm$EXE" \
  --pkg-config="$(to_host_path "$WORK/bin/pkg-config")" \
  --enable-small --enable-pic --enable-shared --disable-static \
  --disable-doc --disable-debug --disable-symver \
  --disable-autodetect --enable-zlib --disable-v4l2-m2m \
  --disable-avdevice --disable-postproc \
  --enable-network \
  --enable-libmp3lame --enable-libopus \
  --disable-hwaccels --disable-indevs --disable-outdevs \
  --disable-encoders --disable-decoders --disable-muxers --disable-demuxers \
  --disable-parsers --disable-bsfs --disable-protocols --disable-filters \
  --enable-encoder=aac,alac,flac,libmp3lame,libopus,mjpeg,mov_text,pcm_f32le,pcm_s16le,pcm_s24le,pcm_s32le,png,srt,vorbis,webvtt \
  --enable-decoder=aac,aac_fixed,aac_latm,ac3,alac,amrnb,amrwb,ass,bmp,eac3,flac,gif,h263,h264,hevc,mjpeg,mov_text,mp3,mp3adu,mp3float,mp3on4,mpeg4,opus,pcm_f32be,pcm_f32le,pcm_s16be,pcm_s16le,pcm_s24be,pcm_s24le,pcm_s32be,pcm_s32le,pcm_u8,png,srt,vorbis,vp8,vp9,webp,webvtt,wmav2 \
  --enable-muxer=adts,asf,flac,image2,ipod,latm,matroska,mjpeg,mov,mp3,mp4,mpeg,mpegts,null,ogg,opus,srt,wav,webm,webvtt \
  --enable-demuxer=aac,ac3,aiff,asf,ass,avi,caf,concat,eac3,flac,flv,hls,image2,matroska,mjpeg,mov,mp3,mpegts,ogg,srt,wav,webm,webvtt \
  --enable-parser=aac,aac_latm,ac3,av1,flac,h263,h264,hevc,mjpeg,mpeg4video,mpegaudio,opus,png,vorbis,vp8,vp9,webp \
  --enable-bsf=aac_adtstoasc,extract_extradata,h264_mp4toannexb,hevc_mp4toannexb,mjpeg2jpeg,setts,vp9_raw_reorder,vp9_superframe,vp9_superframe_split \
  --enable-protocol=async,cache,concat,crypto,fd,file,hls,http,pipe,subfile,tcp \
  --enable-filter=aformat,anull,aresample,asetnsamples,asetpts,atrim,concat,copy,crop,format,hflip,null,rotate,scale,setpts,transpose,trim,vflip,volume \
  --extra-cflags="-Os -fPIC -ffunction-sections -fdata-sections -I$PREFIX_M/include" \
  --extra-ldflags="-L$PREFIX_M/lib ${PAGE_LDFLAG}" \
  --extra-ldexeflags="-pie -Wl,--gc-sections" >/dev/null

echo "Building minimal shared FFmpeg $FFMPEG_VER ($ABI)..."
"$MAKE_BIN" -j"$(nproc)" ffmpeg ffprobe >/dev/null
"$MAKE_BIN" install-progs install-libs >/dev/null

cp -fL "$WORK/prefix/bin/ffmpeg" "$OUT_DIR/libffmpeg.so"
cp -fL "$WORK/prefix/bin/ffprobe" "$OUT_DIR/libffprobe.so"
for lib in avcodec avfilter avformat avutil swresample swscale; do
  cp -fL "$WORK/prefix/lib/lib${lib}.so" "$OUT_DIR/lib${lib}.so"
done
chmod 755 "$OUT_DIR"/*.so

"$STRIP_BIN" --strip-all "$OUT_DIR/libffmpeg.so" "$OUT_DIR/libffprobe.so"
"$STRIP_BIN" --strip-unneeded "$OUT_DIR"/lib*.so

# Verify zero libc++_shared.so, zero DT_TEXTREL, zero versioned SONAME/NEEDED
for f in "${REQUIRED_FILES[@]}"; do
  elf="$OUT_DIR/$f"
  dyn="$("$READELF_BIN" -d "$elf")"
  if printf '%s\n' "$dyn" | grep -q 'libc++_shared'; then
    echo "error: $elf unexpectedly depends on libc++_shared.so" >&2; exit 1
  fi
  if printf '%s\n' "$dyn" | grep -q 'TEXTREL'; then
    echo "error: $elf contains DT_TEXTREL (disallowed on Android)" >&2; exit 1
  fi
  if printf '%s\n' "$dyn" | grep -E 'NEEDED|SONAME' | grep -Eq '\.so\.[0-9]'; then
    echo "error: $elf has versioned .so.N dependency/soname" >&2; exit 1
  fi
done

printf '%s\n' "$BUILD_STAMP" > "$STAMP_FILE"
cd "$ANDROID_DIR"
rm -rf "$WORK"
ls -lh "$OUT_DIR"/*.so
