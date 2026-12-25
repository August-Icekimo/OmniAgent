"""turn 處理失敗時使用者一定收得到回應：例外、逾時、行程重啟留下的孤兒、語音轉寫失敗。

會清空資料表，只在拋棄式資料庫（omni_test）跑；由 omni-agent/scripts/test.sh 執行。
"""
import asyncio
import os
import sys
import tempfile
import uuid
from types import SimpleNamespace

sys.path.insert(0, os.path.abspath('omni-agent/brain'))

import asyncpg

import main
from llm.base import LLMResponse


async def new_turn(pool, status='processing', age=0):
    return await pool.fetchval(
        """INSERT INTO turns (user_id, platform, status, silence_deadline, hard_deadline, updated_at)
           VALUES ($1, 'telegram', $2, NOW(), NOW(), NOW() - make_interval(secs => $3)) RETURNING id""",
        uuid.uuid4(), status, age)


async def state(pool, tid):
    return tuple(await pool.fetchrow('SELECT status, result FROM turns WHERE id = $1', tid))


def request(tid, **msg):
    m = {'id': 'm', 'message_type': 'text', 'user_id': 'u', 'platform': 'telegram', 'text': 'hi', **msg}
    return main.TurnRequest(turn_id=str(tid), user_id='u', platform='telegram', messages=[m])


async def voice(pool):
    """本機聽寫失敗 → 備援聽寫；兩邊都失敗才請使用者重說。備援聽到的「好」不能放行待確認的動作。"""
    with tempfile.NamedTemporaryFile(suffix='.m4a') as f:
        f.write(b'x')
        f.flush()
        att = {'file_id': 'f', 'file_name': 'a.m4a', 'mime_type': 'audio/x-m4a', 'size_bytes': 1,
               'local_path': f.name, 'media_type': 'voice'}
        uid = str(uuid.uuid4())
        for heard, local, content, resumed in (
            ('幫我開燈', None, '幫我開燈', False),
            ('好', None, '好', False),   # 備援聽到的「好」：當一般訊息
            ('不該用到', '好', '好', True),  # 本機聽到的「好」：照常確認
            ('NO_SPEECH', None, None, False),
            ('', None, None, False),
            (RuntimeError('down'), None, None, False),
        ):
            sent, seen = [], []

            async def chat(messages, **kw):
                sent.append(messages[0].content)
                if isinstance(heard, Exception):
                    raise heard
                return LLMResponse(content=heard, model='g', provider='gemini')

            async def local_stt(a, model):
                return {'success': True, 'transcript': local} if local else {'success': False, 'error': 'x'}

            async def conv(**kw):
                seen.append(kw)
                return {'cancelled': False, 'multimodal_failed': False, 'reply_text': 'r', 'model_used': 'm',
                        'context_tokens': 0, 'context_length': 1}

            main.app.state.router, main.app.state.stt_model = SimpleNamespace(chat=chat), object()
            main._transcribe_voice_local, main._execute_conversation = local_stt, conv
            await pool.execute('DELETE FROM home_context')
            await pool.execute('INSERT INTO home_context (key, value) VALUES ($1, $2::jsonb)',
                               f'confirm:pending:{uid}', '{"messages": [], "tool_iterations": 0}')
            t = await new_turn(pool)
            req = request(t, message_type='voice', text='', attachment=att, user_id=uid)
            req.user_id = uid
            await main._process_turn(req)
            status, result = await state(pool, t)
            assert status == 'done', (heard, status)
            if content is None:
                assert '聽不清楚' in result and not seen, (heard, result)
            else:
                assert seen[0]['user_content'] == content and '聽寫' in result, (heard, seen, result)
                assert seen[0]['confirmation_received'] is resumed, (heard, local)
            assert bool(sent) is (local is None)
            if sent:
                assert sent[0][0]['type'] == 'audio' and sent[0][0]['mime_type'] == 'audio/mp4'


FAILED = ('done', main.TURN_FAILED_REPLY)


async def run(pool):
    main.app.state.db_pool, main.app.state.stt_model = pool, None

    async def boom(**kw):
        raise RuntimeError('boom')

    async def hang(**kw):
        await asyncio.sleep(60)

    main._execute_conversation = boom
    t = await new_turn(pool)
    await main._process_turn(request(t))
    assert await state(pool, t) == FAILED, await state(pool, t)
    print('exception: ok')

    main._execute_conversation = hang
    os.environ['TURN_PROCESSING_TIMEOUT'] = '1'
    t = await new_turn(pool)
    await main._process_turn(request(t))
    assert await state(pool, t) == FAILED, await state(pool, t)
    print('timeout: ok')

    await voice(pool)
    print('voice: ok')

    # 週期收割只收過久的；啟動收割全收；其他狀態都不動
    await pool.execute('TRUNCATE turns')
    old, fresh = await new_turn(pool, age=main._turn_stale_seconds() + 5), await new_turn(pool)
    others = [await new_turn(pool, s, age=99999) for s in ('assembling', 'delivered', 'cancelled')]
    assert await main._reap_stale_turns(pool) == 1
    assert await state(pool, old) == FAILED and (await state(pool, fresh))[0] == 'processing'
    assert await main._reap_stale_turns(pool, stale_seconds=0) == 1
    assert await state(pool, fresh) == FAILED
    assert [(await state(pool, t))[0] for t in others] == ['assembling', 'delivered', 'cancelled']
    print('reaper: ok')


async def go():
    pool = await asyncpg.create_pool(os.environ['TEST_DATABASE_URL'])
    try:
        name = await pool.fetchval('SELECT current_database()')
        assert name == 'omni_test', f'refusing to run against {name}'
        await run(pool)
    finally:
        await pool.close()


if __name__ == '__main__':
    asyncio.run(go())
    print('ALL PASSED')
