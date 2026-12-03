import json
import io

from router_mux.chat_bridge import ChatSSE, _final, to_chat, to_responses


def test_chat_bridge_roundtrip():
    r = to_responses({"model": "m", "stream": True, "max_tokens": 9, "reasoning_effort": "low", "messages": [
        {"role": "system", "content": "sys"},
        {"role": "user", "content": [{"type": "text", "text": "hi"}, {"type": "image_url", "image_url": {"url": "data:x"}}]},
        {"role": "assistant", "content": None, "tool_calls": [{"id": "c1", "type": "function", "function": {"name": "f", "arguments": "{}"}}]},
        {"role": "tool", "tool_call_id": "c1", "content": "res"}],
        "tools": [{"type": "function", "function": {"name": "f", "parameters": {"type": "object"}}}],
        "tool_choice": {"type": "function", "function": {"name": "f"}}})
    assert r["instructions"] == "sys" and r["max_output_tokens"] == 9 and r["reasoning"] == {"summary": "auto", "effort": "low"}
    assert [i["type"] for i in r["input"]] == ["message", "function_call", "function_call_output"], r["input"]
    assert r["input"][0]["content"][1] == {"type": "input_image", "image_url": "data:x"}
    assert r["tools"][0]["name"] == "f" and r["tool_choice"] == {"type": "function", "name": "f"}
    out = io.BytesIO(); s = ChatSSE(out, "m")
    for ev in ({"type": "response.reasoning_summary_part.added"},
               {"type": "response.reasoning_summary_text.delta", "delta": "think"},
               {"type": "response.reasoning_summary_part.added"},
               {"type": "response.reasoning_summary_text.delta", "delta": "more"},
               {"type": "response.output_text.delta", "delta": "he"},
               {"type": "response.output_item.added", "item": {"type": "function_call", "id": "i1", "call_id": "c2", "name": "f"}},
               {"type": "response.function_call_arguments.delta", "item_id": "i1", "delta": "{}"},
               {"type": "response.completed", "response": {"usage": {"input_tokens": 3, "output_tokens": 2}}}):
        s.write(f"event: {ev['type']}\ndata: {json.dumps(ev)}\n\n".encode())
    chunks = [json.loads(l[6:]) for l in out.getvalue().decode().split("\n\n") if l.startswith("data: {")]
    assert "".join(c["choices"][0]["delta"].get("reasoning_content", "") for c in chunks) == "think\n\nmore"
    assert chunks[3]["choices"][0]["delta"]["content"] == "he"
    assert chunks[4]["choices"][0]["delta"]["tool_calls"][0]["id"] == "c2"
    assert chunks[5]["choices"][0]["delta"]["tool_calls"][0]["function"]["arguments"] == "{}"
    assert chunks[-1]["choices"][0]["finish_reason"] == "tool_calls" and chunks[-1]["usage"]["total_tokens"] == 5
    assert out.getvalue().endswith(b"data: [DONE]\n\n")
    c = to_chat({"output": [{"type": "reasoning", "summary": [{"type": "summary_text", "text": "a"}, {"type": "summary_text", "text": "b"}]},
                            {"type": "message", "content": [{"type": "output_text", "text": "ok"}]}], "usage": {"input_tokens": 1, "output_tokens": 1}}, "m")
    assert c["choices"][0]["message"]["content"] == "ok" and c["usage"]["total_tokens"] == 2
    assert c["choices"][0]["message"]["reasoning_content"] == "a\n\nb"
    sse = b'event: response.created\ndata: {"type":"response.created"}\n\ndata: {"type":"response.completed","response":{"output":[]}}\n\n'
    assert _final(sse)[0] == {"output": []} and _final(b'{"a":1}')[0] == {"a": 1}
    assert _final(b'data: {"type":"response.failed","response":{"error":{"message":"boom"}}}\n\n') == (None, "boom")
    out = io.BytesIO(); s = ChatSSE(out, "m")
    s.write(b'data: {"type":"response.output_item.done","item":{"type":"reasoning","summary":[{"text":"plan"}]}}\n\n')
    assert json.loads(out.getvalue().decode()[6:].split("\n\n")[0])["choices"][0]["delta"] == {"reasoning_content": "plan"}
    out = io.BytesIO(); s = ChatSSE(out, "m")
    s.write(b'data: {"type":"response.output_item.done","item":{"type":"function_call","id":"x","call_id":"c9","name":"f","arguments":"{\\"a\\":1}"}}\n\n'
            b'data: {"type":"response.completed","response":{}}\n\n')
    ch = [json.loads(l[6:]) for l in out.getvalue().decode().split("\n\n") if l.startswith("data: {")]
    assert ch[0]["choices"][0]["delta"]["tool_calls"][0]["function"] == {"name": "f", "arguments": '{"a":1}'}
    assert ch[1]["choices"][0]["finish_reason"] == "tool_calls"
    assert to_responses({"model": "m", "messages": []}, "medium")["reasoning"] == {"summary": "auto", "effort": "medium"}
