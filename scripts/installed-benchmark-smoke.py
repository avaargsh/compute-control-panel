#!/usr/bin/env python3
"""Offline consumer smoke for an already extracted ccp-benchmark binary.

All weights, requests and GPU samples are synthetic. This script does not
verify a release bundle, contact a model runtime, or certify physical capacity.
"""
import hashlib
import json
import os
from pathlib import Path
import struct
import subprocess
import sys
import tempfile


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def pin(raw):
    return hashlib.sha256(raw).hexdigest()


def encoded(value):
    return json.dumps(value, separators=(",", ":")).encode("utf-8")


def smoke(binary, expected_version, directory):
    env = {"PATH": os.defpath, "HOME": str(directory), "DATABASE_URL": "not-used", "LISTEN_ADDR": "invalid"}
    cases = 0

    def run(*args, reject=False, error_contains=None):
        nonlocal cases
        result = subprocess.run([str(binary), *args], cwd=directory, env=env,
                                capture_output=True, timeout=15)
        if reject:
            require(result.returncode == 1 and not result.stdout and result.stderr,
                    "invalid input did not fail closed: " + args[0])
        else:
            require(result.returncode == 0 and not result.stderr,
                    "command failed: " + args[0] + ": " + result.stderr.decode(errors="replace"))
        if error_contains is not None:
            require(error_contains in result.stderr, "unexpected rejection reason: " + args[0])
        cases += 1
        return result.stdout

    def write(name, raw):
        (directory / name).write_bytes(raw)
        return name

    for flag in ("--version", "-version"):
        require(run(flag).decode() == expected_version + "\n", "build identity mismatch")
    run("--version", "-raw", "missing", reject=True)
    revision = "a" * 40
    config = encoded(dict(model_type="llama", architectures=["LlamaForCausalLM"], hidden_size=8,
                          num_attention_heads=2, num_key_value_heads=1, num_hidden_layers=2,
                          max_position_embeddings=64, dtype="float16"))
    request = dict(ModelRevision=revision, ConfigSHA256=pin(config), Runtime="vllm", RuntimeVersion="fixture",
                   RuntimeConfigSHA256="b" * 64, WeightLayoutSHA256="c" * 64, WeightFormat="fp16",
                   TotalParameters=1024, TP=1, PP=1, ContextTokens=4, ConcurrentSequences=1, BlockTokens=4,
                   KVBits=16, MarginBPS=1000, Ranks=[dict(LocalLayers=2, ResidentParameters=1024,
                                                          RuntimeOverheadBytes=100)], CandidateBytes=[2503, 2504])
    memory = ["memory", "-config", write("config.json", config), "-request", write("request.json", encoded(request))]
    base = run(*memory)
    report = json.loads(base)
    require(report["Version"] == "ccp/hf-memory-report/v1" and report["EvidenceStatus"] == "UNATTESTED", "memory contract")
    require(report["Replica"]["MaxRequiredBytes"] == 2504 and
            [c["FitsByBytes"] for c in report["Candidates"]] == [False, True], "memory capacity boundary")
    estimate = run(*memory, "-estimate-sha256").decode().strip()
    require(estimate == pin(base.rstrip(b"\n")), "base estimate digest")

    # Existing independently calculated MLP floor:
    # Qwen2 attention projections 320 + gated MLP projections 768 = 1088.
    dense_config = encoded(dict(model_type="qwen2", architectures=["Qwen2ForCausalLM"], hidden_size=8,
                                num_attention_heads=4, num_key_value_heads=1, num_hidden_layers=2,
                                max_position_embeddings=64, dtype="float16", intermediate_size=16))
    dense_request = dict(request, ConfigSHA256=pin(dense_config))
    dense_request.pop("CandidateBytes")
    for n in (1087, 1088):
        dense_request.update(TotalParameters=n,
                             Ranks=[dict(LocalLayers=2, ResidentParameters=n, RuntimeOverheadBytes=100)])
        dense_args = ["memory", "-config", write("dense-config.json", dense_config),
                      "-request", write("dense-request.json", encoded(dense_request))]
        if n == 1087:
            run(*dense_args, reject=True, error_contains=b"MLP projection minimum")
        else:
            require(json.loads(run(*dense_args))["EvidenceStatus"] == "UNATTESTED", "valid dense minimum")

    headers, contents = {}, {}
    for name in ("a", "b"):
        header = encoded({name: dict(dtype="F16", shape=[512], data_offsets=[0, 1024])})
        raw = struct.pack("<Q", len(header)) + header + bytes(1024)
        filename = write(name + ".safetensors", raw)
        headers[filename], contents[filename] = pin(header), pin(raw)
    index = encoded(dict(metadata=dict(total_size=2048), weight_map={"a": "a.safetensors", "b": "b.safetensors"}))
    shards = memory + ["-weights-index", write("index.json", index), "-weights-index-sha256", pin(index),
                       "-weights-shard-pins", write("headers.json", encoded(headers)),
                       "-weights-shard-content-pins", write("contents.json", encoded(contents))]
    verified = json.loads(run(*shards))
    inventory = verified.pop("ShardedWeightInventory")
    require(inventory["EvidenceStatus"] == "CONTENT_DIGEST_MATCH" and inventory["Parameters"] == 1024 and
            inventory["PayloadBytes"] == 2048 and len(inventory["Shards"]) == 2 and verified == report,
            "sharded content inventory")
    require(run(*shards, "-estimate-sha256").decode().strip() == estimate, "verified estimate digest")
    weight = directory / "b.safetensors"
    data = weight.read_bytes()
    weight.write_bytes(data[:-1] + b"\x01")
    run(*shards, "-estimate-sha256", reject=True)
    weight.write_bytes(data)
    run(*memory, "-weights-shard-content-pins=", "-estimate-sha256", reject=True)

    points = []
    for concurrency, first in ((1, 200), (2, 900), (4, 200)):
        run_id = "fixture-" + str(concurrency)
        raw = encoded(dict(run_id=run_id, request_id="a", scenario="fixture", model_revision=revision,
                           success=True, input_tokens=100, output_tokens=3, start_ms=0, end_ms=1000,
                           first_content_token_ms=first)) + b"\n"
        name = write(run_id + ".jsonl", raw)
        expected = dict(SHA256=pin(raw), RunID=run_id, Scenario="fixture", ModelRevision=revision)
        points.append(dict(nominal_concurrency=concurrency, raw=name, expected=expected))
    first = points[0]
    raw_args = ["-raw", first["raw"], "-sha256", first["expected"]["SHA256"], "-run", first["expected"]["RunID"],
                "-scenario", "fixture", "-model-revision", revision]
    benchmark = json.loads(run(*raw_args))
    require(benchmark["version"] == "ccp/benchmark-report/v1" and benchmark["evidence_status"] == "UNATTESTED" and
            benchmark["report"]["Summary"]["P95TTFTms"] == 200 and not benchmark["report"]["ITLAvailable"], "raw report")
    run(*raw_args, "-sha256", "0" * 64, reject=True)
    manifest = dict(version="ccp/slo-scan-manifest/v1", points=points,
                    limits=dict(MinSuccessfulSamples=1, MinSuccessRate=1, MaxP95TTFTms=400,
                                MaxP95TPOTms=700, MaxP95E2Ems=1800, MinOutputTokensPerSecond=1))
    scan = json.loads(run("scan", "-manifest", write("scan.json", encoded(manifest))))
    require(scan["Version"] == "ccp/slo-scan/v1" and scan["EvidenceStatus"] == "UNATTESTED" and
            scan["MaxPassingPrefixConcurrency"] == 1 and
            [p["Status"] for p in scan["Points"]] == ["PASS", "SLO_MISS", "PASS"], "scan passing prefix")
    manifest["points"][1]["expected"]["SHA256"] = "0" * 64
    run("scan", "-manifest", write("scan-bad.json", encoded(manifest)), reject=True)

    metric = "exclusive-device-sampled-used-bytes"
    times = ["2026-12-09T12:00:00Z", "2026-12-09T12:00:01Z", "2026-12-09T12:00:02Z"]
    samples = b"".join(encoded(dict(version="ccp/hf-memory-sample/v1", run_id="synthetic", estimate_sha256=estimate,
                                    metric=metric, tp_rank=0, pp_rank=0, device_id="gpu-fixture", at=at,
                                    used_bytes=used)) + b"\n" for at, used in zip(times, (2000, 2600, 2200)))
    observation = dict(Version="ccp/hf-memory-peak/v1", EstimateSHA256=estimate, RunID="synthetic",
                       SourceSHA256=pin(samples), Metric=metric, ObservedAt=times[-1],
                       Ranks=[dict(TPRank=0, PPRank=0, DeviceID="gpu-fixture", PeakBytes=2600)])
    calibrate = ["calibrate", "-config", "config.json", "-request", "request.json", "-observation",
                 write("observation.json", encoded(observation)), "-source", write("samples.jsonl", samples),
                 "-window-start", times[0], "-max-sample-gap", "1s", "-as-of", "2026-12-09T12:01:00Z", "-max-age", "1h"]
    result = json.loads(run(*calibrate))
    coverage = result["SampleCoverage"]
    require(result["Version"] == "ccp/hf-memory-calibration/v1" and result["EvidenceStatus"] == "UNATTESTED" and
            result["MaxAbsoluteErrorBytes"] == 324 and result["Ranks"][0]["ExceedsRequiredBytes"] and
            coverage["Status"] == "DIGEST_MATCHED_SAMPLES" and coverage["SampleCount"] == 3 and
            coverage["ObservedMaxGapNanoseconds"] == 1000000000, "calibration coverage")
    write("samples.jsonl", samples + b"\n")
    run(*calibrate, reject=True)
    print(f"installed_benchmark_smoke=PASS cases={cases} synthetic=true physical_gpu=false evidence=UNATTESTED")


def main():
    if len(sys.argv) != 3 or not sys.argv[2].startswith("ccp-benchmark "):
        raise SystemExit("usage: installed-benchmark-smoke.py BINARY EXPECTED_VERSION_LINE")
    binary = Path(sys.argv[1]).resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix="ccp-benchmark-smoke-") as directory:
        smoke(binary, sys.argv[2], Path(directory))


if __name__ == "__main__":
    main()
