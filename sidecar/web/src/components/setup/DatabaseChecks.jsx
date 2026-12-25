import { useState } from 'react'
import { BackupAnswer } from '../BackupAnswer'
import { aliasProblem } from '../../pages/databases/databaseAlias'
import { DoctorReport } from './DoctorReport'
import { useDoctor } from './doctor'

function Checks({ database, admin }) {
  const doctor = useDoctor(database)
  return <div className="space-y-3 p-3 border rounded">
    <BackupAnswer database={database} canEdit={admin} />
    <DoctorReport doctor={doctor} database={database} />
    <button type="button" className="underline" onClick={doctor.retry} disabled={doctor.loading}>
      Check again
    </button>
  </div>
}

export function DatabaseChecks({ database, role }) {
  const [open, setOpen] = useState(false)
  if (aliasProblem(database)) return null
  return <div className="text-sm space-y-2">
    <button type="button" className="underline min-h-11" aria-expanded={open}
      onClick={() => setOpen(!open)}>Access and backups for <bdi>{database}</bdi></button>
    {open && <Checks key={database} database={database} admin={role === 'admin'} />}
  </div>
}
