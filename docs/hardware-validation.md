# CVMS hardware validation notes

## Verified in this workspace

- CPU H.264 and H.265 synthetic pipelines passed.
- Live MSE/fMP4, RTSP H.264/H.265, and WebRTC RTP output passed local integration tests with real peers.
- These tests do not require a physical camera or a GPU.

## Current accelerator limitations

### CUDA

`nvidia-smi` reports an RTX 4090 with 24564 MiB total memory. Another process
(`strata-nemochonk`, PID 11925 in the current session) is using 22986 MiB;
the GPU is therefore effectively full. A minimal FFmpeg CUDA test fails during
`cuCtxCreate` with `CUDA_ERROR_OUT_OF_MEMORY`. Do not kill that process without
explicit approval.

### VAAPI

`/dev/dri/renderD128` exists, but the installed VAAPI driver modules do not
include a usable NVIDIA driver. FFmpeg tests with `LIBVA_DRIVER_NAME=nvidia`,
`iHD`, and `i965` all fail to initialize the VAAPI connection with an unknown
libva error. QSV and D3D11VA have no matching hardware in this machine; PCI
inspection shows only the NVIDIA display adapter.

## Re-run after environment changes

Free enough GPU memory or obtain explicit approval to stop the other workload,
then run:

```sh
ffmpeg -hide_banner -loglevel error -hwaccel cuda \
  -f lavfi -i testsrc=s=640x360:r=10 -frames:v 10 \
  -c:v h264_nvenc -f null -
```

For VAAPI, install and configure a compatible driver first, then run:

```sh
LIBVA_DRIVER_NAME=nvidia ffmpeg -hide_banner -loglevel error \
  -vaapi_device /dev/dri/renderD128 \
  -f lavfi -i testsrc=s=640x360:r=10 -frames:v 10 \
  -c:v h264_vaapi -f null -
```

A successful command must produce video without a device-initialization error.
QSV and D3D11VA require their respective hardware and should remain marked
unverified on this machine.

A user-mode staged instance was started from `server/builds` and `client/builds`.
Persistent user systemd units for `cvms-server` and `cvms-client` are active and
enabled. System-wide service installation remains pending because passwordless
sudo is unavailable. No critical GPU process was stopped and no driver was
installed. System-wide deployment requires administrator authentication and the
backup, monitoring, and rollback steps in `docs/deployment-runbook.md`.
