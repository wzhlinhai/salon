import { describe, expect, it } from 'vitest'
import { laneLayout } from '~/utils/lanes'

const span = (key: string, start: number, end: number) => ({ key, start, end })

describe('laneLayout', () => {
  it('不重叠的各占整列', () => {
    const got = laneLayout([span('a', 0, 30), span('b', 30, 60)])
    expect(got.get('a')).toEqual({ lane: 0, lanes: 1 })
    expect(got.get('b')).toEqual({ lane: 0, lanes: 1 })
  })

  it('重叠的并排，各占一半', () => {
    const got = laneLayout([span('b', 10, 40), span('a', 0, 30)])
    expect(got.get('a')).toEqual({ lane: 0, lanes: 2 })
    expect(got.get('b')).toEqual({ lane: 1, lanes: 2 })
  })

  it('一串连着重叠的算一组，空出来的道给后面的用；后面不重叠的不受影响', () => {
    const got = laneLayout([span('a', 0, 60), span('b', 0, 20), span('c', 30, 50), span('d', 70, 80)])
    expect(got.get('a')).toEqual({ lane: 0, lanes: 2 })
    expect(got.get('b')).toEqual({ lane: 1, lanes: 2 })
    expect(got.get('c')).toEqual({ lane: 1, lanes: 2 })
    expect(got.get('d')).toEqual({ lane: 0, lanes: 1 })
  })

  it('首尾相接的块接着用空出来的道', () => {
    const got = laneLayout([span('a', 0, 60), span('b', 0, 30), span('c', 30, 50)])
    expect(got.get('c')).toEqual({ lane: 1, lanes: 2 })
  })

  it('正好接在一组最后结束处的块另起一组', () => {
    const got = laneLayout([span('a', 0, 30), span('b', 10, 30), span('c', 30, 40)])
    expect(got.get('a')).toEqual({ lane: 0, lanes: 2 })
    expect(got.get('c')).toEqual({ lane: 0, lanes: 1 })
  })

  it('同时开始、同时结束的照传进来的顺序排道', () => {
    const got = laneLayout([span('x', 0, 30), span('y', 0, 30)])
    expect(got.get('x')).toEqual({ lane: 0, lanes: 2 })
    expect(got.get('y')).toEqual({ lane: 1, lanes: 2 })
  })

  it('三条同时重叠分三道', () => {
    const got = laneLayout([span('a', 0, 30), span('b', 5, 30), span('c', 10, 30)])
    expect([...got.values()].map(v => v.lanes)).toEqual([3, 3, 3])
    expect(new Set([...got.values()].map(v => v.lane)).size).toBe(3)
  })
})
