import { Field, MessagesElsewhere, SectionHeading } from '../fields'

export function AlertingTab(props) {
  return (
    <div>
      <SectionHeading>Alerting</SectionHeading>
      <MessagesElsewhere />
      <Field label="Cooldown (minutes)"
        configKey="alerting.cooldown_minutes" {...props} />
      <Field label="Quiet Hours Start"
        configKey="alerting.quiet_hours_start" type="text"
        help="HH:MM format, e.g. 22:00" {...props} />
      <Field label="Quiet Hours End"
        configKey="alerting.quiet_hours_end" type="text"
        help="HH:MM format, e.g. 06:00" {...props} />
    </div>
  )
}
