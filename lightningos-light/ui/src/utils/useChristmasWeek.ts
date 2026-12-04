import { useEffect, useState } from 'react'

function isChristmasWeek(date: Date): boolean {
  if (date.getMonth() !== 11) return false

  const christmas = new Date(date.getFullYear(), 11, 25)
  const daysSinceMonday = (christmas.getDay() + 6) % 7
  const firstDay = 25 - daysSinceMonday
  return date.getDate() >= firstDay && date.getDate() < firstDay + 7
}

export default function useChristmasWeek(): boolean {
  const [active, setActive] = useState(() => isChristmasWeek(new Date()))

  useEffect(() => {
    let timer: number
    const refresh = () => {
      window.clearTimeout(timer)
      const now = new Date()
      setActive(isChristmasWeek(now))
      const nextMidnight = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1)
      timer = window.setTimeout(refresh, nextMidnight.getTime() - now.getTime())
    }

    refresh()
    document.addEventListener('visibilitychange', refresh)
    return () => {
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', refresh)
    }
  }, [])

  return active
}
