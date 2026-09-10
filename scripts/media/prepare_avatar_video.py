"""Prepare a screen-recorded avatar video for LIVENTO compositing.

The tool crops the portrait player area, removes the background with a
human-segmentation model, keeps the dominant person silhouette, and writes a
transparent VP9 WebM. A preview mode processes one frame before a full render.
"""

from __future__ import annotations

import argparse
import subprocess
import sys
from pathlib import Path

import cv2
import numpy as np
from rembg import new_session, remove


WATERMARK_ZONES: dict[str, tuple[tuple[int, int, int, int], ...]] = {
    "male": (
        (58, 400, 165, 555),
        (270, 385, 425, 555),
    ),
    "female": (
        (8, 125, 105, 350),
        (320, 125, 425, 350),
        (8, 360, 112, 555),
        (322, 360, 414, 555),
    ),
}


def parse_crop(value: str) -> tuple[int, int, int, int]:
    try:
        x, y, width, height = (int(part.strip()) for part in value.split(","))
    except (TypeError, ValueError) as exc:
        raise argparse.ArgumentTypeError("crop must be x,y,width,height") from exc
    if min(x, y) < 0 or width <= 0 or height <= 0:
        raise argparse.ArgumentTypeError("crop values must be non-negative and sized")
    return x, y, width, height


def clean_alpha(rgba: np.ndarray) -> np.ndarray:
    """Keep the dominant connected silhouette and feather its edge."""
    alpha = rgba[:, :, 3]
    binary = np.where(alpha >= 12, 255, 0).astype(np.uint8)
    count, labels, stats, _ = cv2.connectedComponentsWithStats(binary, 8)
    if count > 1:
        main_label = 1 + int(np.argmax(stats[1:, cv2.CC_STAT_AREA]))
        main_area = int(stats[main_label, cv2.CC_STAT_AREA])
        keep = labels == main_label
        for label in range(1, count):
            area = int(stats[label, cv2.CC_STAT_AREA])
            if area >= max(300, int(main_area * 0.015)):
                keep |= labels == label
        alpha = np.where(keep, alpha, 0).astype(np.uint8)

    # Segmentation can leave tiny transparent islands inside dark clothing.
    # Fill only enclosed holes; gaps connected to the canvas edge (for
    # example, between an arm and the torso) remain untouched.
    inverse = np.where(alpha >= 12, 0, 255).astype(np.uint8)
    hole_count, hole_labels, hole_stats, _ = cv2.connectedComponentsWithStats(
        inverse,
        8,
    )
    height, width = alpha.shape
    for label in range(1, hole_count):
        x, y, hole_width, hole_height, area = hole_stats[label]
        enclosed = (
            x > 0
            and y > 0
            and x + hole_width < width
            and y + hole_height < height
        )
        if enclosed and area <= 600:
            alpha[hole_labels == label] = 255

    kernel = np.ones((3, 3), np.uint8)
    alpha = cv2.morphologyEx(alpha, cv2.MORPH_CLOSE, kernel)
    alpha = cv2.GaussianBlur(alpha, (0, 0), 0.75)
    rgba[:, :, 3] = alpha
    return rgba


def suppress_watermarks(rgba: np.ndarray, profile: str) -> np.ndarray:
    """Inpaint low-saturation watermark strokes inside known screen zones."""
    if profile == "none":
        return rgba
    zones = WATERMARK_ZONES.get(profile)
    if zones is None:
        raise ValueError(f"unknown watermark profile: {profile}")

    height, width = rgba.shape[:2]
    scale_x = width / 426
    scale_y = height / 720
    rgb = rgba[:, :, :3].copy()
    hsv = cv2.cvtColor(rgb, cv2.COLOR_RGB2HSV)
    mask = np.zeros((height, width), dtype=np.uint8)

    for ref_x1, ref_y1, ref_x2, ref_y2 in zones:
        x1 = max(0, min(width, int(round(ref_x1 * scale_x))))
        y1 = max(0, min(height, int(round(ref_y1 * scale_y))))
        x2 = max(x1, min(width, int(round(ref_x2 * scale_x))))
        y2 = max(y1, min(height, int(round(ref_y2 * scale_y))))
        roi = hsv[y1:y2, x1:x2]
        alpha_roi = rgba[y1:y2, x1:x2, 3]
        if roi.size == 0:
            continue

        visible = alpha_roi > 32
        if not np.any(visible):
            continue
        saturation = roi[:, :, 1]
        value = roi[:, :, 2]
        median_saturation = float(np.median(saturation[visible]))
        median_value = float(np.median(value[visible]))
        value_delta = 8 if profile == "female" else 18
        saturation_ratio = 0.78 if profile == "female" else 0.68
        candidates = (
            visible
            & (value >= min(235, median_value + value_delta))
            & (saturation <= max(48, median_saturation * saturation_ratio))
        )
        mask[y1:y2, x1:x2] = np.where(candidates, 255, 0).astype(np.uint8)

    if profile == "female":
        mask = cv2.dilate(mask, np.ones((5, 5), np.uint8), iterations=2)
        inpaint_radius = 5
    else:
        mask = cv2.dilate(mask, np.ones((3, 3), np.uint8), iterations=1)
        inpaint_radius = 3
    if np.any(mask):
        bgr = cv2.cvtColor(rgb, cv2.COLOR_RGB2BGR)
        restored = cv2.inpaint(bgr, mask, inpaint_radius, cv2.INPAINT_TELEA)
        rgba[:, :, :3] = cv2.cvtColor(restored, cv2.COLOR_BGR2RGB)
    return rgba


def crop_and_resize(
    frame: np.ndarray,
    crop: tuple[int, int, int, int],
    output_height: int,
) -> np.ndarray:
    x, y, width, height = crop
    if y + height > frame.shape[0] or x + width > frame.shape[1]:
        raise ValueError(
            f"crop {crop} exceeds source frame {frame.shape[1]}x{frame.shape[0]}"
        )
    portrait = frame[y : y + height, x : x + width]
    output_width = int(round(width * output_height / height / 2) * 2)
    return cv2.resize(portrait, (output_width, output_height), cv2.INTER_AREA)


def segment_frame(
    frame: np.ndarray,
    session: object,
    watermark_profile: str,
    lower_body_anchor: np.ndarray | None = None,
) -> np.ndarray:
    rgb = cv2.cvtColor(frame, cv2.COLOR_BGR2RGB)
    result = remove(
        rgb,
        session=session,
        alpha_matting=False,
        post_process_mask=True,
    )
    if not isinstance(result, np.ndarray) or result.shape[2] != 4:
        raise RuntimeError("background removal did not return an RGBA frame")
    rgba = clean_alpha(np.array(result, copy=True))
    rgba = suppress_watermarks(rgba, watermark_profile)
    if lower_body_anchor is not None:
        height = rgba.shape[0]
        blend_start = int(height * 0.80)
        blend_end = int(height * 0.86)
        row_weights = np.clip(
            (np.arange(height, dtype=np.float32) - blend_start)
            / max(1, blend_end - blend_start),
            0,
            1,
        )[:, None]
        anchor_alpha = lower_body_anchor[:, :, 3]
        anchor_pixels = anchor_alpha > 0
        weights = np.where(anchor_pixels, row_weights, 0).astype(np.float32)
        current_rgb = rgba[:, :, :3].astype(np.float32)
        anchor_rgb = lower_body_anchor[:, :, :3].astype(np.float32)
        rgba[:, :, :3] = np.clip(
            current_rgb * (1 - weights[:, :, None])
            + anchor_rgb * weights[:, :, None],
            0,
            255,
        ).astype(np.uint8)
        rgba[:, :, 3] = np.maximum(
            rgba[:, :, 3],
            np.clip(anchor_alpha.astype(np.float32) * weights, 0, 255).astype(np.uint8),
        )
    return rgba


def read_frame_at(capture: cv2.VideoCapture, seconds: float) -> np.ndarray:
    capture.set(cv2.CAP_PROP_POS_MSEC, seconds * 1000)
    ok, frame = capture.read()
    if not ok:
        raise RuntimeError(f"could not read a frame at {seconds:.2f}s")
    return frame


def write_preview(
    capture: cv2.VideoCapture,
    output: Path,
    seconds: float,
    crop: tuple[int, int, int, int],
    output_height: int,
    session: object,
    watermark_profile: str,
    stabilize_lower_body_time: float | None,
) -> None:
    lower_body_anchor: np.ndarray | None = None
    if stabilize_lower_body_time is not None:
        reference_frame = read_frame_at(capture, stabilize_lower_body_time)
        reference_prepared = crop_and_resize(reference_frame, crop, output_height)
        lower_body_anchor = segment_frame(
            reference_prepared,
            session,
            watermark_profile,
        )
        lower_body_anchor[:, :, 3] = np.where(
            lower_body_anchor[:, :, 3] >= 24,
            lower_body_anchor[:, :, 3],
            0,
        ).astype(np.uint8)
    frame = read_frame_at(capture, seconds)
    prepared = crop_and_resize(frame, crop, output_height)
    rgba = segment_frame(
        prepared,
        session,
        watermark_profile,
        lower_body_anchor,
    )
    output.parent.mkdir(parents=True, exist_ok=True)
    bgra = cv2.cvtColor(rgba, cv2.COLOR_RGBA2BGRA)
    if not cv2.imwrite(str(output), bgra):
        raise RuntimeError(f"could not write preview to {output}")


def render_video(
    capture: cv2.VideoCapture,
    output: Path,
    ffmpeg: Path,
    crop: tuple[int, int, int, int],
    output_height: int,
    target_fps: float,
    session: object,
    max_duration: float | None,
    watermark_profile: str,
    stabilize_lower_body_time: float | None,
) -> None:
    source_fps = capture.get(cv2.CAP_PROP_FPS) or target_fps
    source_frames = capture.get(cv2.CAP_PROP_FRAME_COUNT)
    duration = source_frames / source_fps
    if max_duration is not None:
        duration = min(duration, max_duration)

    output_width = int(round(crop[2] * output_height / crop[3] / 2) * 2)
    frame_count = max(1, int(np.floor(duration * target_fps)))
    output.parent.mkdir(parents=True, exist_ok=True)

    command = [
        str(ffmpeg),
        "-hide_banner",
        "-loglevel",
        "warning",
        "-y",
        "-f",
        "rawvideo",
        "-pixel_format",
        "rgba",
        "-video_size",
        f"{output_width}x{output_height}",
        "-framerate",
        f"{target_fps:g}",
        "-i",
        "-",
        "-an",
        "-c:v",
        "libvpx-vp9",
        "-pix_fmt",
        "yuva420p",
        "-auto-alt-ref",
        "0",
        "-b:v",
        "0",
        "-crf",
        "25",
        str(output),
    ]

    process = subprocess.Popen(command, stdin=subprocess.PIPE)
    assert process.stdin is not None

    lower_body_anchor: np.ndarray | None = None
    if stabilize_lower_body_time is not None:
        reference_frame = read_frame_at(capture, stabilize_lower_body_time)
        reference_prepared = crop_and_resize(reference_frame, crop, output_height)
        reference_rgba = segment_frame(
            reference_prepared,
            session,
            watermark_profile,
        )
        lower_body_anchor = reference_rgba.copy()
        lower_body_anchor[:, :, 3] = np.where(
            reference_rgba[:, :, 3] >= 24,
            reference_rgba[:, :, 3],
            0,
        ).astype(np.uint8)
        capture.set(cv2.CAP_PROP_POS_FRAMES, 0)

    ok, frame = capture.read()
    source_index = 0
    if not ok:
        raise RuntimeError("could not read the first source frame")

    try:
        for index in range(frame_count):
            desired_source_index = int(round(index * source_fps / target_fps))
            while source_index < desired_source_index:
                ok, frame = capture.read()
                source_index += 1
                if not ok:
                    raise RuntimeError(
                        f"source ended at frame {source_index} before output frame {index}"
                    )
            prepared = crop_and_resize(frame, crop, output_height)
            rgba = segment_frame(
                prepared,
                session,
                watermark_profile,
                lower_body_anchor,
            )
            process.stdin.write(rgba.tobytes())
            if index % max(1, int(target_fps * 5)) == 0:
                progress = min(100, int(index * 100 / frame_count))
                print(f"progress={progress}% frame={index}/{frame_count}", flush=True)
    finally:
        process.stdin.close()

    return_code = process.wait()
    if return_code != 0:
        raise RuntimeError(f"ffmpeg exited with code {return_code}")


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--input", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--crop", type=parse_crop, default=(640, 0, 640, 1080))
    parser.add_argument("--height", type=int, default=720)
    parser.add_argument("--fps", type=float, default=25)
    parser.add_argument("--model", default="u2net_human_seg")
    parser.add_argument(
        "--watermark-profile",
        choices=("none", "male", "female"),
        default="none",
    )
    parser.add_argument("--ffmpeg", type=Path)
    parser.add_argument("--preview-time", type=float)
    parser.add_argument("--max-duration", type=float)
    parser.add_argument(
        "--stabilize-lower-body-time",
        type=float,
        help="Reference frame used to keep a mostly stationary lower body visible",
    )
    return parser


def main() -> int:
    args = build_parser().parse_args()
    capture = cv2.VideoCapture(str(args.input))
    if not capture.isOpened():
        raise RuntimeError(f"could not open {args.input}")

    session = new_session(args.model)
    try:
        if args.preview_time is not None:
            write_preview(
                capture,
                args.output,
                args.preview_time,
                args.crop,
                args.height,
                session,
                args.watermark_profile,
                args.stabilize_lower_body_time,
            )
        else:
            if args.ffmpeg is None:
                raise ValueError("--ffmpeg is required for full video output")
            render_video(
                capture,
                args.output,
                args.ffmpeg,
                args.crop,
                args.height,
                args.fps,
                session,
                args.max_duration,
                args.watermark_profile,
                args.stabilize_lower_body_time,
            )
    finally:
        capture.release()
    return 0


if __name__ == "__main__":
    sys.exit(main())
