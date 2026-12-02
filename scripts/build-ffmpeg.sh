#!/usr/bin/env bash
# SID Remote 용 최소 FFmpeg (Windows x64) 빌드
#  - 화면 캡처: ddagrab (DXGI Desktop Duplication, GPU)
#  - 하드웨어 압축: NVIDIA(nvenc) · AMD(amf) · Windows Media Foundation(인텔 등) — H.264 / H.265 / AV1
#  - 그 외 기능은 모두 뺌 → 작은 실행 파일, LGPL (GPL 코덱 없음)
# 사용: scripts/build-ffmpeg.sh <출력파일>   (Ubuntu + mingw-w64 필요)
set -euo pipefail

FFMPEG_VER="${FFMPEG_VER:-n7.1.1}"
NVHDR_VER="${NVHDR_VER:-n12.0.16.1}"   # NVIDIA 드라이버 522 이상에서 동작 (AV1 지원 최소 버전)
OUT="${1:-ffmpeg-sid.exe}"
WORK="${WORK:-/tmp/ffbuild}"
PREFIX="$WORK/prefix"
CROSS=x86_64-w64-mingw32-

mkdir -p "$WORK" "$PREFIX/include"
cd "$WORK"

# NVIDIA 헤더
if [ ! -d nv-codec-headers ]; then
  git clone --depth 1 --branch "$NVHDR_VER" https://github.com/FFmpeg/nv-codec-headers.git
fi
make -C nv-codec-headers PREFIX="$PREFIX" install >/dev/null

# AMD AMF 헤더 (헤더만 받음)
if [ ! -d AMF ]; then
  git clone --depth 1 --filter=blob:none --sparse https://github.com/GPUOpen-LibrariesAndSDKs/AMF.git
  git -C AMF sparse-checkout set amf/public/include
fi
mkdir -p "$PREFIX/include/AMF"
cp -r AMF/amf/public/include/* "$PREFIX/include/AMF/"

# FFmpeg
if [ ! -d ffmpeg ]; then
  git clone --depth 1 --branch "$FFMPEG_VER" https://github.com/FFmpeg/FFmpeg.git ffmpeg
fi
cd ffmpeg
export PKG_CONFIG_PATH="$PREFIX/lib/pkgconfig"
./configure \
  --target-os=mingw32 --arch=x86_64 --cross-prefix=$CROSS --pkg-config=pkg-config \
  --prefix="$PREFIX" --extra-cflags="-I$PREFIX/include -O2" --extra-ldflags="-static -L$PREFIX/lib" \
  --enable-static --disable-shared --disable-debug --disable-doc --disable-autodetect \
  --disable-everything --disable-network --disable-postproc \
  --enable-avdevice --enable-avfilter --enable-swscale \
  --enable-d3d11va --enable-mediafoundation --enable-ffnvcodec --enable-nvenc --enable-amf \
  --enable-indev=lavfi --enable-decoder=wrapped_avframe,rawvideo \
  --enable-filter=ddagrab,hwdownload,hwmap,hwupload,format,scale,null,fps \
  --enable-encoder=h264_nvenc,hevc_nvenc,av1_nvenc,h264_amf,hevc_amf,av1_amf,h264_mf,hevc_mf \
  --enable-muxer=h264,hevc,ivf,null,rawvideo \
  --enable-bsf=h264_metadata,hevc_metadata,av1_metadata \
  --enable-parser=h264,hevc,av1 \
  --enable-protocol=pipe,file \
  > "$WORK/configure.log" 2>&1 || { tail -40 "$WORK/configure.log"; exit 1; }
make -j"$(nproc)" >"$WORK/make.log" 2>&1 || { tail -40 "$WORK/make.log"; exit 1; }
${CROSS}strip ffmpeg.exe
cd - >/dev/null
cp "$WORK/ffmpeg/ffmpeg.exe" "$OUT"
ls -la "$OUT"
