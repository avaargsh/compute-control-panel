#!/usr/bin/env python3
"""Offline, pinned upstream CompOpt integration smoke; no CCP or OT writes."""

import argparse
import json
import math
from pathlib import Path
import subprocess
import sys

PIN = "4d9bfdc10d9c4bc42f99339a1913de3f64abe1ed"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("checkout", type=Path, help="trusted local CompOpt checkout")
    args = parser.parse_args()
    checkout = args.checkout.resolve()
    revision = subprocess.check_output(
        ["git", "-C", str(checkout), "rev-parse", "HEAD"], text=True
    ).strip()
    if revision != PIN:
        raise SystemExit(f"expected CompOpt {PIN}, got {revision}")
    if subprocess.check_output(
        ["git", "-C", str(checkout), "status", "--porcelain", "--untracked-files=no"],
        text=True,
    ).strip():
        raise SystemExit("tracked upstream files must be clean")
    sys.path.insert(0, str(checkout))
    import compopt
    import gymnasium
    import numpy as np
    from compopt.scheduling.jobs import Job
    from compopt.scheduling.scheduler import Scheduler, SchedulerConfig, SchedulingPolicy

    env = compopt.make(
        "JointDC-v0", normalize_obs=False, seed=42, n_racks=1,
        servers_per_rack=2, gpus_per_server=1, n_jobs=10, episode_length_s=120,
    )
    temperatures = []
    try:
        obs, _ = env.reset(seed=42)
        for step in range(12):
            action = {"cooling": np.array([0.7, 0.7, 0.7], dtype=np.float32), "scheduling": 0}
            obs, reward, terminated, truncated, info = env.step(action)
            temp = float(info["T_hotspot_C"])
            if not all(np.isfinite(v).all() for v in obs.values()) or not all(
                math.isfinite(v) for v in (temp, reward)
            ):
                raise RuntimeError("non-finite simulation")
            temperatures.append(temp)
            if terminated or truncated:
                if step != 11:
                    raise RuntimeError("simulation ended early")
                break
    finally:
        env.close()

    # Isolated scheduler test, not a thermal policy wired into the joint env.
    allocations = {}
    for policy in (SchedulingPolicy.FCFS, SchedulingPolicy.THERMAL_AWARE):
        scheduler = Scheduler(SchedulerConfig(total_nodes=3, policy=policy))
        job = Job(job_id=1, nodes_required=1)
        scheduler.submit(job)
        scheduler.step(10, node_temperatures={0: 85.0, 1: 55.0, 2: 70.0})
        allocations[policy.value] = job.assigned_nodes
    if allocations != {"fcfs": [0], "thermal_aware": [1]}:
        raise RuntimeError(f"unexpected isolated scheduler allocations: {allocations}")

    print(json.dumps({
        "scope": "synthetic_simulation_only",
        "upstream_revision": revision,
        "python": sys.version.split()[0],
        "numpy": np.__version__,
        "gymnasium": gymnasium.__version__,
        "joint_environment": "JointDC-v0",
        "normalized_observations": False,
        "seed": 42,
        "steps": len(temperatures),
        "maximum_simulated_hotspot_celsius": max(temperatures),
        "final_queue_length": info["queue_length"],
        "isolated_scheduler_allocations": allocations,
        "production_qualified": False,
    }, indent=2, allow_nan=False))


if __name__ == "__main__":
    main()
