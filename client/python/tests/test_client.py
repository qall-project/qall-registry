# Copyright 2026 Scaleway
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     https://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

import concurrent.futures
import os
import random
import string
import threading
import uuid
from typing import Dict, List

import pytest

import qall_registry_client.v1 as registry
from qall_data.codec import DEFAULT_CODEC
from qall_data import Block, Tag, TaskEnvironment, TaskNode, TaskPayload
from qall_registry_client.v1 import GrpcRegistryClient, RegistryClient


DEFAULT_ENV = TaskEnvironment(
    image="docker-proxy.internal.scaleway.com/python:3.11-slim",
    requirements=["requests", "pydantic", "numpy"],
)


class _MockMemoryRegistryServer(RegistryClient):
    def __init__(self):
        self._lock = threading.Lock()
        self.blocks: Dict[str, bytes] = {}
        self.tags: Dict[str, Tag] = {}

    def check(self, hashes: List[str]) -> List[str]:
        with self._lock:
            return [h for h in hashes if h not in self.blocks]

    def push(self, blocks: List[Block]) -> int:
        written = 0
        with self._lock:
            for b in blocks:
                if b.hash not in self.blocks:
                    self.blocks[b.hash] = b.data
                    written += 1
        return written

    def get(self, hashes: List[str]) -> List[Block]:
        with self._lock:
            return [
                Block(hash=h, data=self.blocks[h]) for h in hashes if h in self.blocks
            ]

    def tag(self, tag: Tag) -> str:
        uri = f"{tag.name}:{tag.version}"
        with self._lock:
            self.tags[uri] = tag
            if tag.version != "latest":
                self.tags[f"{tag.name}:latest"] = Tag(
                    name=tag.name, version="latest", root_hash=tag.root_hash
                )
        return uri

    def resolve(self, name: str, version: str) -> str:
        uri = f"{name}:{version}"
        with self._lock:
            if uri in self.tags:
                return self.tags[uri].root_hash
        return ""

    def untag(self, name: str, version: str) -> bool:
        uri = f"{name}:{version}"
        with self._lock:
            if uri in self.tags:
                del self.tags[uri]
                return True
        return False

    def list_tags(self, name: str) -> List[Tag]:
        with self._lock:
            return [tag for tag in self.tags.values() if tag.name == name]


@pytest.fixture
def test_env():
    server_url = os.getenv("QALL_REGISTRY_URL")

    if server_url:
        server = GrpcRegistryClient(url=server_url)
    else:
        server = _MockMemoryRegistryServer()

    try:
        yield server, DEFAULT_CODEC
    finally:
        if hasattr(server, "close"):
            server.close()


def gen_random_code() -> str:
    nonce = "".join(random.choices(string.ascii_letters + string.digits, k=8))
    return f"def run_{nonce}():\n    return 'quantum_boost'"


def unique_name(prefix: str) -> str:
    return f"{prefix}_{uuid.uuid4().hex[:8]}"


def make_task_payload(code: str | None = None) -> TaskPayload:
    return TaskPayload(
        code=code if code is not None else gen_random_code(),
        code_format="raw",
        environment=DEFAULT_ENV,
    )


def test_pipeline_push_deduplicates_via_server_check(test_env):
    server, codec = test_env
    wf_name = unique_name("vqe_chemistry")

    payload = make_task_payload()
    p_blk = payload.to_block(codec)

    node = TaskNode(payload_hash=p_blk.hash)
    n_blk = node.to_block(codec)

    res1 = registry.push(
        name=wf_name,
        version="v1.0.0",
        payloads=[payload],
        nodes=[node],
        root_hash=n_blk.hash,
        client=server,
        codec=codec,
    )

    assert res1.total_blocks_count == 2
    assert len(res1.uploaded_blocks) == 2
    assert server.resolve(wf_name, "latest") == n_blk.hash
    assert registry.resolve(server, wf_name, "latest") == n_blk.hash
    assert registry.resolve(server, wf_name) == n_blk.hash
    assert registry.resolve(server, f"{wf_name}:latest") == n_blk.hash

    # Pushing the exact same DAG under a new tag must upload 0 blocks.
    res2 = registry.push(
        name=wf_name,
        version="v1.0.1",
        payloads=[payload],
        nodes=[node],
        root_hash=n_blk.hash,
        client=server,
        codec=codec,
    )

    assert res2.total_blocks_count == 2
    assert len(res2.uploaded_blocks) == 0


def test_pull_and_complete_object_deserialization(test_env):
    server, codec = test_env
    wf_name = unique_name("analog_algo")

    payload = make_task_payload()
    p_blk = payload.to_block(codec)
    node = TaskNode(payload_hash=p_blk.hash)
    n_blk = node.to_block(codec)

    server.push([p_blk, n_blk])
    server.tag(Tag(name=wf_name, version="v2.0", root_hash=n_blk.hash))

    pull_result = registry.pull(
        client=server, name=wf_name, version="v2.0", codec=codec
    )

    assert pull_result.total_blocks_count == 2
    assert len(pull_result.downloaded_blocks) == 2
    assert isinstance(pull_result.nodes[0], TaskNode)
    assert isinstance(pull_result.payloads[0], TaskPayload)


def test_get_with_corrupted_server_response_must_fail(test_env):
    server, codec = test_env

    if not isinstance(server, _MockMemoryRegistryServer):
        pytest.skip("This test is only relevant for the in-memory mock server")

    valid_payload = make_task_payload()
    v_blk = valid_payload.to_block(codec)

    server.blocks[v_blk.hash] = b"CORRUPTED_BIN_DATA_INJECTED_DURING_TRANSIT"

    with pytest.raises(ValueError) as exc_info:
        registry.get(client=server, hashes=[v_blk.hash], codec=codec)

    assert "Cryptographic integrity violation" in str(exc_info.value)


def test_pipeline_partial_modification_delta_push(test_env):
    server, codec = test_env
    wf_name = unique_name("partial_update_wf")

    shared_payload = make_task_payload(code=gen_random_code())
    shared_p_blk = shared_payload.to_block(codec)
    shared_node = TaskNode(payload_hash=shared_p_blk.hash)
    shared_n_blk = shared_node.to_block(codec)

    root_payload_v1 = make_task_payload(code=gen_random_code())
    r1_p_blk = root_payload_v1.to_block(codec)
    root_node_v1 = TaskNode(
        payload_hash=r1_p_blk.hash,
        children={"shared": shared_n_blk.hash},
    )
    r1_n_blk = root_node_v1.to_block(codec)

    res_v1 = registry.push(
        name=wf_name,
        version="v1.0.0",
        root_hash=r1_n_blk.hash,
        payloads=[shared_payload, root_payload_v1],
        nodes=[shared_node, root_node_v1],
        client=server,
        codec=codec,
    )

    assert res_v1.total_blocks_count == 4
    assert len(res_v1.uploaded_blocks) == 4

    # Only the root payload and root node change; the shared child subgraph stays intact.
    root_payload_v2 = make_task_payload(code=f"{root_payload_v1.code}\n# updated")
    r2_p_blk = root_payload_v2.to_block(codec)
    root_node_v2 = TaskNode(
        payload_hash=r2_p_blk.hash,
        children={"shared": shared_n_blk.hash},
    )
    r2_n_blk = root_node_v2.to_block(codec)

    res_v2 = registry.push(
        name=wf_name,
        version="v2.0.0",
        root_hash=r2_n_blk.hash,
        payloads=[shared_payload, root_payload_v2],
        nodes=[shared_node, root_node_v2],
        client=server,
        codec=codec,
    )

    assert res_v2.total_blocks_count == 4
    assert len(res_v2.uploaded_blocks) == 2


def test_tag_latest_overwriting_lifecycle(test_env):
    server, codec = test_env
    wf_name = unique_name("rollover_wf")

    p_v1 = make_task_payload(code="def root(): return 'A'")
    p1_blk = p_v1.to_block(codec)
    n1_blk = TaskNode(payload_hash=p1_blk.hash).to_block(codec)
    server.push([p1_blk, n1_blk])
    server.tag(Tag(name=wf_name, version="v1.0.0", root_hash=n1_blk.hash))
    assert server.resolve(wf_name, "latest") == n1_blk.hash

    p_v2 = make_task_payload(code="def root(): return 'B'")
    p2_blk = p_v2.to_block(codec)
    n2_blk = TaskNode(payload_hash=p2_blk.hash).to_block(codec)
    server.push([p2_blk, n2_blk])
    server.tag(Tag(name=wf_name, version="v2.0.0", root_hash=n2_blk.hash))
    assert server.resolve(wf_name, "latest") == n2_blk.hash

    p_v1_fix = make_task_payload(code="def root(): return 'A_fixed'")
    p3_blk = p_v1_fix.to_block(codec)
    n3_blk = TaskNode(payload_hash=p3_blk.hash).to_block(codec)
    server.push([p3_blk, n3_blk])
    server.tag(Tag(name=wf_name, version="v1.0.1", root_hash=n3_blk.hash))
    assert server.resolve(wf_name, "latest") == n3_blk.hash


def test_workflow_complete_lifecycle_stateless(test_env):
    server, codec = test_env
    wf_name = unique_name("vqe_stateless_pipeline")

    payload = make_task_payload()
    p_blk = payload.to_block(codec)
    node = TaskNode(payload_hash=p_blk.hash)
    n_blk = node.to_block(codec)

    push_res = registry.push(
        name=wf_name,
        version="v1.0.0",
        payloads=[payload],
        nodes=[node],
        root_hash=n_blk.hash,
        client=server,
        codec=codec,
    )
    assert push_res.total_blocks_count == 2
    assert len(push_res.uploaded_blocks) == 2

    resolved_root = registry.resolve(client=server, name=wf_name, version="v1.0.0")
    assert resolved_root == n_blk.hash

    get_res = registry.get(
        client=server, hashes=[resolved_root], recursive=True, codec=codec
    )
    assert get_res.total_blocks_count == 2
    assert len(get_res.downloaded_blocks) == 2
    assert any(b.hash == p_blk.hash for b in get_res.blocks)

    pull_res = registry.pull(
        client=server,
        name=wf_name,
        version="latest",
        codec=codec,
    )
    assert pull_res.total_blocks_count == 2
    assert len(pull_res.downloaded_blocks) == 2
    assert len(pull_res.nodes) == 1
    assert len(pull_res.payloads) == 1
    assert isinstance(pull_res.nodes[0], TaskNode)
    assert isinstance(pull_res.payloads[0], TaskPayload)


def test_workflow_tag_management_stateless(test_env):
    server, codec = test_env
    wf_name = unique_name("tag_admin_wf")

    payload = make_task_payload()
    p_blk = payload.to_block(codec)
    n_blk = TaskNode(payload_hash=p_blk.hash).to_block(codec)
    server.push([p_blk, n_blk])

    new_tag = Tag(name=wf_name, version="v3.1.4", root_hash=n_blk.hash)
    tag_uri = registry.tag(client=server, tag=new_tag)
    assert tag_uri == f"{wf_name}:v3.1.4"

    all_tags = registry.list_tags(client=server, name=wf_name)
    assert len(all_tags) == 2
    assert any(t.version == "v3.1.4" for t in all_tags)
    assert any(t.version == "latest" for t in all_tags)

    untag_success = registry.untag(client=server, name=wf_name, version="v3.1.4")
    assert untag_success is True

    remaining_tags = registry.list_tags(client=server, name=wf_name)
    assert len(remaining_tags) == 1
    assert remaining_tags[0].version == "latest"

    assert registry.resolve(client=server, name=wf_name, version="v3.1.4") == ""


def test_concurrent_furious_push_race_condition(test_env):
    server, codec = test_env

    blk = make_task_payload().to_block(codec)
    unconfirmed_hashes = [blk.hash]

    def simulate_concurrent_user() -> int:
        missing = server.check(unconfirmed_hashes)
        if missing:
            return server.push([blk])
        return 0

    with concurrent.futures.ThreadPoolExecutor(max_workers=10) as executor:
        futures = [executor.submit(simulate_concurrent_user) for _ in range(10)]
        results = [f.result() for f in concurrent.futures.as_completed(futures)]

    assert all(isinstance(res, int) for res in results)
    assert sum(results) >= 1
    assert server.check(unconfirmed_hashes) == []
    assert len(server.get(unconfirmed_hashes)) == 1
