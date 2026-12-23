"""最終回覆清理：一般程式碼要保留，跑過 terminal 才清掉程式碼區塊；仿造的檢視連結一律清掉。

需要 brain 的相依套件，在 brain image 裡跑（於 repo 根目錄）：
    podman run --rm --network none -v "$PWD:/repo:ro" -w /repo --entrypoint python <brain image> -B test_reply_sanitize.py
"""
import asyncio
import os
import sys
from types import SimpleNamespace as NS

sys.path.insert(0, os.path.abspath('omni-agent/brain') if os.path.isdir('omni-agent/brain') else '/app')

from agent import graph
from llm import Message, Role

CODE = '給你：\n\n```python\nprint(1)\n```\n\n完成'


def reply(content, *tools):
    async def chat(*a, **k):
        return NS(content=content, tool_calls=None, provider='p', usage={})
    msgs = [Message(role=Role.USER, content='x')] + [
        Message(role=Role.TOOL, content='out', tool_call_id='t', name=n) for n in tools]
    return asyncio.run(graph.agent_node({
        'messages': msgs, 'system_prompt': '', 'model_router': NS(chat=chat), 'user_role': 'admin'}))['final_reply']


if __name__ == '__main__':
    assert reply(CODE) == CODE
    assert reply(CODE, 'web_search') == CODE
    assert reply('```\nabc') == '```\nabc'
    assert 'print' not in reply(CODE, 'terminal') and '完成' in reply(CODE, 'terminal')
    assert 'abc' not in reply('好\n```\nabc', 'web_search', 'terminal')
    assert 'terminal/view' not in reply('好 [看](https://h/terminal/view/abc)')
    print('ALL PASSED')
