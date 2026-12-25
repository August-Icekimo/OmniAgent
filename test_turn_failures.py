"""turn 處理失敗時使用者一定收得到回應：例外、逾時、行程重啟留下的孤兒、語音轉寫失敗。

會清空資料表，只在拋棄式資料庫（omni_test）跑；由 omni-agent/scripts/test.sh 執行。
"""
import asyncio
import os
import sys
import uuid

sys.path.insert(0, os.path.abspath('omni-agent/brain'))

import asyncpg

import main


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

    t = await new_turn(pool)
    await main._process_turn(request(t, message_type='voice', text=''))
    status, result = await state(pool, t)
    assert status == 'done' and '語音' in result, (status, result)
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
