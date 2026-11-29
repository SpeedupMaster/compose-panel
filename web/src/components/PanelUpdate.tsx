import { useEffect, useState } from 'react'
import { ago, dateTime, get, post } from '../api'
import { useAuth } from '../auth'
import { Card, Confirm, ErrorBox, Icon, Loading, LogView, Modal, SecretBox, useJobLog, useLoad, useToast } from './ui'

export type PanelUpdateInfo = {
  currentVersion: string
  image: string
  supported: boolean
  reason: string
  pinned: boolean
  latestVersion: string
  newerRelease: boolean
  remoteDigest: string
  localDigest?: string
  updateAvailable: boolean
  checkedAt: number
  error: string
  workingDir: string
  manualCommand: string
  upgrading: boolean
  source?: string
  changesUrl?: string
  last?: { ok: boolean; fromVersion: string; toVersion: string; actor: string; startedAt: number; finishedAt: number; error?: string; log?: string }
}

const shortDigest = (d?: string) => (d ? d.replace(/^sha256:/, '').slice(0, 12) : '')

export function PanelUpdateCard() {
  const { refresh } = useAuth()
  const toast = useToast()
  const openJob = useJobLog()
  const { data, error, reload } = useLoad(() => get<PanelUpdateInfo>('/system/update'), [])
  const [fresh, setFresh] = useState<PanelUpdateInfo>()
  const [checking, setChecking] = useState(false)
  const [confirm, setConfirm] = useState(false)
  const [job, setJob] = useState<{ id: string; bootId: string } | null>(null)
  const [waitBoot, setWaitBoot] = useState<string | null>(null)
  const [showLog, setShowLog] = useState(false)
  const info = fresh ?? data

  // Right after a restart the new panel is still collecting the helper's result.
  const settling = !!info?.upgrading && !job && !waitBoot
  useEffect(() => {
    if (!settling) return
    const t = window.setInterval(() => {
      get<PanelUpdateInfo>('/system/update').then((st) => {
        setFresh(st)
        if (!st.upgrading) refresh()
      }).catch(() => {})
    }, 3000)
    return () => window.clearInterval(t)
  }, [settling]) // eslint-disable-line react-hooks/exhaustive-deps

  // Follow the upgrade job; once it hands over to the helper, wait for the restart.
  useEffect(() => {
    if (!job) return
    let stopped = false
    const tick = async () => {
      if (stopped) return
      try {
        const j = await get<any>(`/jobs/${job.id}`)
        if (j.status === 'running' || j.status === 'queued') {
          window.setTimeout(tick, 1200)
          return
        }
        const st = await get<PanelUpdateInfo>('/system/update')
        setFresh(st)
        if (j.status === 'success' && st.upgrading) {
          setWaitBoot(job.bootId)
        } else if (j.status === 'success') {
          toast.ok('已经是最新版本')
          refresh()
        } else {
          toast.err(j.error || '升级失败')
        }
        setJob(null)
      } catch {
        if (!stopped) window.setTimeout(tick, 2000)
      }
    }
    tick()
    return () => {
      stopped = true
    }
  }, [job]) // eslint-disable-line react-hooks/exhaustive-deps

  if (!info) return <Card title="版本更新">{error ? <ErrorBox error={error} /> : <Loading />}</Card>

  const check = async () => {
    setChecking(true)
    try {
      const r = await post<PanelUpdateInfo>('/system/update/check')
      setFresh(r)
      refresh()
      if (r.error) toast.err(r.error)
      else toast.ok(r.updateAvailable ? '发现新版本' : '已经是最新版本')
    } catch (e) {
      toast.err(e)
    } finally {
      setChecking(false)
    }
  }
  const upgrade = async () => {
    const r = await post<{ jobId: string; bootId: string }>('/system/update')
    openJob(r.jobId, '升级面板')
    setJob({ id: r.jobId, bootId: r.bootId })
  }

  const busy = !!job || info.upgrading
  const latest = info.latestVersion ? `v${info.latestVersion}` : '—'
  const sameVersionBuild = info.updateAvailable && info.supported && !info.newerRelease
  return (
    <Card
      title="版本更新"
      actions={<button className="btn btn-sm" disabled={checking || busy} onClick={check}><Icon name="refresh" size={16} />{checking ? '检查中…' : '检查更新'}</button>}
    >
      <div className="col" style={{ gap: 12 }}>
        <dl className="kv">
          <dt>当前版本</dt>
          <dd className="mono">v{info.currentVersion}{info.localDigest && <span className="label" style={{ marginLeft: 8 }}>{shortDigest(info.localDigest)}</span>}</dd>
          <dt>最新版本</dt>
          <dd className="mono">
            {latest}
            {info.updateAvailable ? <span className="badge run" style={{ marginLeft: 8 }}><span className="dot" />有更新</span> : info.checkedAt > 0 && !info.error ? <span className="badge ok" style={{ marginLeft: 8 }}>已是最新</span> : null}
          </dd>
          <dt>镜像</dt><dd className="mono" style={{ fontSize: 12 }}>{info.image || '—'}</dd>
          <dt>上次检查</dt><dd>{info.checkedAt ? `${dateTime(info.checkedAt)}（${ago(info.checkedAt)}）` : '尚未检查'}</dd>
        </dl>

        {info.error && <div className="alert warn"><Icon name="alert" />{info.error}</div>}

        {busy ? (
          <div className="alert run"><Icon name="restart" />正在升级面板…{job && <button className="btn btn-sm btn-ghost" style={{ marginLeft: 'auto' }} onClick={() => openJob(job.id, '升级面板')}>查看日志</button>}</div>
        ) : info.supported ? (
          info.updateAvailable ? (
            <div className="alert run" style={{ alignItems: 'center', flexWrap: 'wrap' }}>
              <Icon name="rocket" />
              <span className="grow">
                {sameVersionBuild ? `镜像 ${info.image} 有新的构建（远程 ${shortDigest(info.remoteDigest)}）。` : `可以升级到 ${latest}。`}
              </span>
              <div className="row wrap" style={{ gap: 8 }}>
                {info.changesUrl && <a className="btn btn-sm" href={info.changesUrl} target="_blank" rel="noreferrer"><Icon name="external" size={16} />更新内容</a>}
                <button className="btn btn-sm btn-primary" onClick={() => setConfirm(true)}>立即升级</button>
              </div>
            </div>
          ) : info.newerRelease ? (
            <div className="alert warn"><Icon name="alert" />有更高的版本 {latest}，但当前镜像标签 <code>{info.image}</code> 不会指向它。请修改部署目录 .env 中的 PANEL_IMAGE 后执行 <code>docker compose up -d</code>。</div>
          ) : null
        ) : (
          <div className="col" style={{ gap: 8 }}>
            <div className={info.updateAvailable ? 'alert run' : 'alert off'}><Icon name={info.updateAvailable ? 'rocket' : 'alert'} />{info.updateAvailable ? `有新版本 ${latest}。` : ''}无法在面板内一键升级：{info.reason}</div>
            <SecretBox label="在服务器上手动升级" value={info.manualCommand} />
          </div>
        )}

        {info.last && (
          <div className="col" style={{ gap: 8 }}>
            <div className="row wrap" style={{ gap: 8, alignItems: 'center' }}>
              <span className="label">上次升级</span>
              {info.last.ok ? <span className="badge ok">成功</span> : <span className="badge err">失败</span>}
              <span className="mono">v{info.last.fromVersion} → v{info.last.toVersion}</span>
              <span className="muted">{info.last.actor} · {ago(info.last.finishedAt)}</span>
              {info.last.log && <button className="btn btn-sm btn-ghost" onClick={() => setShowLog(!showLog)}>{showLog ? '收起日志' : '查看日志'}</button>}
            </div>
            {!info.last.ok && info.last.error && <div className="alert err">{info.last.error}</div>}
            {showLog && info.last.log && <LogView lines={info.last.log.split('\n')} height={220} follow={false} />}
          </div>
        )}
      </div>

      {confirm && (
        <Confirm title="升级面板" confirmText="开始升级" onClose={() => setConfirm(false)} onConfirm={upgrade}>
          <div className="col" style={{ gap: 10 }}>
            <p style={{ margin: 0 }}>
              将拉取 <code>{info.image}</code> 的最新镜像，然后由一个临时的升级助手容器在部署目录 <code>{info.workingDir}</code> 中执行
              <code> docker compose up -d</code> 重建面板容器。
            </p>
            <p style={{ margin: 0 }}>面板会中断约 10–30 秒，完成后页面自动刷新；已部署的项目、数据库与 Caddy 不受影响。</p>
            <p className="label" style={{ margin: 0 }}>
              升级会读取部署目录中的 compose 文件和 .env。如果当初是通过 shell 中 export 的环境变量（如 PANEL_ROOT）启动的，请先把它们写入 .env，否则会回落为默认值。建议升级前先备份面板数据。
            </p>
          </div>
        </Confirm>
      )}
      {waitBoot && <UpgradeWaitModal prevBootId={waitBoot} onFailed={setFresh} onGaveUp={() => { setWaitBoot(null); reload(); setFresh(undefined) }} />}
    </Card>
  )
}

function UpgradeWaitModal({ prevBootId, onFailed, onGaveUp }: { prevBootId: string; onFailed: (st: PanelUpdateInfo) => void; onGaveUp: () => void }) {
  const [elapsed, setElapsed] = useState(0)
  const [state, setState] = useState<'wait' | 'timeout' | 'failed'>('wait')
  const [failure, setFailure] = useState('')

  useEffect(() => {
    let stopped = false
    const started = Date.now()
    const tick = async () => {
      if (stopped) return
      const sec = Math.floor((Date.now() - started) / 1000)
      setElapsed(sec)
      if (sec >= 180) {
        setState('timeout')
        return
      }
      try {
        const res = await fetch('/api/setup/status', { cache: 'no-store' })
        if (res.ok) {
          const data = await res.json().catch(() => null)
          if (data?.bootId && data.bootId !== prevBootId) {
            stopped = true
            window.location.reload()
            return
          }
          // Still the old process: if the helper already gave up, say so instead of waiting.
          if (sec >= 8) {
            const st = await get<PanelUpdateInfo>('/system/update').catch(() => null)
            if (st && !st.upgrading && st.last && !st.last.ok) {
              stopped = true
              setFailure(st.last.error || '升级失败')
              setState('failed')
              onFailed(st)
              return
            }
          }
        }
      } catch {
        // the panel is restarting
      }
      if (!stopped) window.setTimeout(tick, 1000)
    }
    const t = window.setTimeout(tick, 1500)
    return () => {
      stopped = true
      window.clearTimeout(t)
    }
  }, [prevBootId]) // eslint-disable-line react-hooks/exhaustive-deps

  return (
    <Modal title="正在升级面板…" closable={state !== 'wait'} onClose={onGaveUp}>
      <div className="col" style={{ gap: 12 }}>
        {state === 'wait' && <div className="alert run"><Icon name="restart" />新镜像已就绪，正在重建面板容器（已等待 {elapsed} 秒）。完成后页面会自动刷新。</div>}
        {state === 'failed' && (
          <>
            <div className="alert err"><Icon name="alert" />升级未完成：{failure}</div>
            <p className="label" style={{ margin: 0 }}>面板仍在运行旧版本，可在「版本更新」中查看升级助手的日志。</p>
            <div><button className="btn" onClick={onGaveUp}>关闭</button></div>
          </>
        )}
        {state === 'timeout' && (
          <>
            <div className="alert warn"><Icon name="alert" />等待面板重启超时。可以稍后手动刷新页面；若面板无法访问，请在服务器上执行 <code>docker compose ps</code> 和 <code>docker logs panel</code> 检查。</div>
            <div className="row" style={{ gap: 8 }}>
              <button className="btn btn-primary" onClick={() => window.location.reload()}>刷新页面</button>
              <button className="btn" onClick={onGaveUp}>关闭</button>
            </div>
          </>
        )}
      </div>
    </Modal>
  )
}
