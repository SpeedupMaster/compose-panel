import { useState } from 'react'
import { ago, dateTime, get, post, put, qs } from '../api'
import { useCan } from '../auth'
import { PolicyModal } from './Backups'
import { CronTasks } from './ProjectExtras'
import { MobileCard, ResponsiveTable, joinInline } from '../components/ResponsiveList'
import { Card, Empty, ErrorBox, Field, JobStatus, Loading, Modal, Page, Pager, Select, Tabs, useJobLog, useLoad, useToast } from '../components/ui'

export default function Jobs() {
  const [tab, setTab] = useState<'jobs' | 'cron' | 'schedules'>('jobs')
  return (
    <Page title="任务中心" sub="部署、备份、恢复等耗时操作都在这里排队执行">
      <Tabs tabs={[['jobs', '任务'], ['cron', '容器定时任务'], ['schedules', '全部计划']]} value={tab} onChange={setTab} />
      {tab === 'jobs' && <JobList />}
      {tab === 'cron' && <CronTasks />}
      {tab === 'schedules' && <Schedules />}
    </Page>
  )
}

const kinds: [string, string][] = [['', '全部类型'], ['deploy', '部署'], ['backup', '备份'], ['project', '项目操作'], ['database', '数据库'], ['cron', '定时任务'], ['images', '镜像检查'], ['system', '系统']]

function JobList() {
  const [status, setStatus] = useState('')
  const [kind, setKind] = useState(() => new URLSearchParams(location.search).get('kind') || '')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(() => Number(localStorage.getItem('jobs.pageSize')) || 20)
  const { data, error } = useLoad(
    () => get<{ items: any[]; total: number; page: number; pageSize: number }>('/jobs' + qs({ page, pageSize, status: status || undefined, kind: kind || undefined })),
    [status, kind, page, pageSize], 4000)
  const items = data?.items
  const openJob = useJobLog()
  return (
    <section className="card">
      <div className="card-head">
        <div className="row wrap">
          <Select className="filter-select" aria-label="状态" value={status} onChange={(v) => { setStatus(v); setPage(1) }}>
            <option value="">全部状态</option>
            <option value="active">进行中/排队</option>
            <option value="success">成功</option>
            <option value="failed">失败</option>
            <option value="canceled">已取消</option>
          </Select>
          <Select className="filter-select" aria-label="类型" value={kind} onChange={(v) => { setKind(v); setPage(1) }}>
            {kinds.map(([k, l]) => <option key={k} value={k}>{l}</option>)}
          </Select>
        </div>
      </div>
      <ErrorBox error={error} />
      {!items ? <Loading /> : items.length === 0 ? <Empty>没有任务。</Empty> : (
        <>
        <ResponsiveTable
          table={
            <div className="table-wrap">
              <table>
                <thead><tr><th>任务</th><th>状态</th><th>发起人</th><th>创建</th><th>耗时</th></tr></thead>
                <tbody>
                  {items.map((j) => (
                    <tr key={j.id} className="clickable" onClick={() => openJob(j.id, j.title)}>
                      <td><div style={{ fontWeight: 500 }}>{j.title}</div><div className="label mono">{j.kind}</div></td>
                      <td><JobStatus s={j.status} />{j.error && <div className="label ellipsis" style={{ maxWidth: 320, color: '#A41E14' }} title={j.error}>{j.error}</div>}</td>
                      <td>{j.actor}</td>
                      <td className="muted nowrap" title={dateTime(j.createdAt)}>{ago(j.createdAt)}</td>
                      <td className="muted nowrap">{j.finishedAt && j.startedAt ? `${j.finishedAt - j.startedAt} 秒` : j.status === 'running' ? '…' : '—'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          }
          cards={items.map((j) => (
            <MobileCard
              key={j.id}
              onClick={() => openJob(j.id, j.title)}
              title={j.title}
              sub={joinInline([<span key="k" className="mono">{j.kind}</span>, j.actor, ago(j.createdAt)])}
              badges={<JobStatus s={j.status} />}
              extra={j.error ? <div className="label" style={{ color: '#A41E14', overflowWrap: 'anywhere' }}>{j.error}</div> : undefined}
              meta={[
                { label: '创建时间', value: dateTime(j.createdAt) },
                { label: '耗时', value: j.finishedAt && j.startedAt ? `${j.finishedAt - j.startedAt} 秒` : j.status === 'running' ? '进行中' : '—' },
              ]}
            />
          ))}
        />
        <Pager page={data!.page} pageSize={data!.pageSize} total={data!.total} onPage={setPage}
          onPageSize={(n) => { localStorage.setItem('jobs.pageSize', String(n)); setPageSize(n); setPage(1) }} />
        </>
      )}
    </section>
  )
}

const scheduleKind: Record<string, string> = { backup: '备份策略', cron: '容器定时任务', drill: '恢复演练' }

function Schedules() {
  const { data, error, reload } = useLoad(() => get<any>('/schedules'), [], 30000)
  const can = useCan()
  const toast = useToast()
  const openJob = useJobLog()
  const [edit, setEdit] = useState<any>(null)
  const [policy, setPolicy] = useState<any>(null)
  const [sources, setSources] = useState<any>(null)
  if (!data) return error ? <ErrorBox error={error} /> : <Loading />
  const run = async (s: any) => {
    try {
      const r = await post(`/schedules/${encodeURIComponent(s.key)}/run`)
      if (r.jobId) openJob(r.jobId, s.name)
      else toast.ok('已执行')
    } catch (e) {
      toast.err(e)
    }
  }
  // Backup policies open the full policy editor (storage, retention, …); other schedules only have a cron spec.
  const openEdit = async (s: any) => {
    if (s.kind !== 'backup') return setEdit(s)
    try {
      const id = Number(s.key.replace('policy:', ''))
      const [list, src] = await Promise.all([get<any[]>('/backup-policies'), sources ? Promise.resolve(sources) : get<any>('/backup-sources')])
      const p = list.find((x) => x.id === id)
      if (!p) throw new Error('备份策略不存在或无权访问')
      setSources(src)
      setPolicy({ ...p })
    } catch (e) {
      toast.err(e)
    }
  }
  const canEdit = (s: any) => (s.kind === 'backup' ? can.operator : can.admin)
  const actions = (s: any) => (
    <div className="row" style={{ gap: 6, justifyContent: 'flex-end' }}>
      {canEdit(s) && <button className="btn btn-sm" onClick={() => openEdit(s)}>编辑</button>}
      {can.operator && <button className="btn btn-sm" onClick={() => run(s)}>立即运行</button>}
    </div>
  )
  return (
    <Card title={`定时计划（时区 ${data.timezone}）`} pad={false}>
      <ResponsiveTable
        table={
          <div className="table-wrap">
            <table>
              <thead><tr><th>名称</th><th>类型</th><th>计划</th><th>上次</th><th>下次</th><th></th></tr></thead>
              <tbody>
                {data.items.map((s: any) => (
                  <tr key={s.key}>
                    <td>{s.name}{s.target && <div className="label">{s.target}</div>}</td>
                    <td>{scheduleKind[s.kind] || '系统'}</td>
                    <td className="mono">{s.spec}</td>
                    <td className="muted nowrap">{s.prev ? ago(s.prev) : '—'}</td>
                    <td className="muted nowrap">{s.next ? dateTime(s.next) : '—'}</td>
                    <td>{actions(s)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        }
        cards={data.items.map((s: any) => (
          <MobileCard
            key={s.key}
            title={s.name}
            sub={s.target}
            badges={<span className="badge off">{scheduleKind[s.kind] || '系统'}</span>}
            meta={[
              { label: '计划', value: s.spec, mono: true },
              { label: '上次', value: s.prev ? ago(s.prev) : '—' },
              { label: '下次', value: s.next ? dateTime(s.next) : '—', full: true },
            ]}
            actions={can.operator ? actions(s) : undefined}
          />
        ))}
      />
      {policy && <PolicyModal p={policy} sources={sources} onClose={() => setPolicy(null)} onSaved={() => { setPolicy(null); toast.ok('备份策略已更新'); reload() }} />}
      {edit && <EditSchedule item={edit} onClose={() => setEdit(null)} onSaved={() => { setEdit(null); reload() }} />}
    </Card>
  )
}

const cronPresets: [string, string][] = [['@every 6h', '每 6 小时'], ['0 * * * *', '每小时'], ['0 3 * * *', '每天 03:00'], ['0 4 * * 0', '每周日 04:00'], ['0 3 1 * *', '每月 1 日 03:00']]

function EditSchedule({ item, onClose, onSaved }: { item: any; onClose: () => void; onSaved: () => void }) {
  const toast = useToast()
  const [spec, setSpec] = useState<string>(item.spec)
  const [busy, setBusy] = useState(false)
  const save = async () => {
    setBusy(true)
    try {
      await put(`/schedules/${encodeURIComponent(item.key)}`, { spec })
      toast.ok('计划已更新')
      onSaved()
    } catch (e) {
      toast.err(e)
    } finally {
      setBusy(false)
    }
  }
  return (
    <Modal
      title={`编辑计划：${item.name}`}
      onClose={onClose}
      footer={<><button className="btn" onClick={onClose}>取消</button><button className="btn btn-primary" disabled={busy || !spec.trim() || spec.trim() === item.spec} onClick={save}>{busy ? '保存中…' : '保存'}</button></>}
    >
      <Field label="Cron 表达式" hint="分 时 日 月 周，例如 0 3 * * *；也支持 @every 6h、@daily">
        <input className="input mono" value={spec} onChange={(e) => setSpec(e.target.value)} onKeyDown={(e) => { if (e.key === 'Enter' && spec.trim() && spec.trim() !== item.spec) save() }} spellCheck={false} autoComplete="off" autoFocus />
      </Field>
      <div className="row wrap" style={{ gap: 6 }}>
        {cronPresets.map(([v, l]) => (
          <button key={v} type="button" className={'chip' + (spec.trim() === v ? ' on' : '')} onClick={() => setSpec(v)}>{l}</button>
        ))}
      </div>
    </Modal>
  )
}
