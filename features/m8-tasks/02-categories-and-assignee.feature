@M8 @rfc-16
Feature: People sort shared tasks into categories and say who does what
  As people keeping a list together across Domains
  We want to put a task in categories and assign it to one of us
  So that everyone sees the same labels and knows who does it

  # Categories and the assignee are the task's, not the person's (RFC 16.3,
  # 16.7, ADR 26 in ../webmail-server/docs/adr/): they travel whole with
  # every change, as the title and the due date do. Only a member of the
  # list can be assigned, and someone who leaves is no longer shown as
  # doing anything.

  Background:
    Given Alice and Ann have accounts on 103mail.com
    And Bob and Carol have accounts on example.com
    And Erin and Eddie have accounts on mail.acme.test

  @rfc-16.3 @rfc-16.7
  Scenario: Categories and who does a task read the same for every member, until the one doing it leaves
    Given Alice shared the list "Chores" with Ann, Bob and Erin
    And Alice added "Vacuum", "Groceries" and "Windows" to "Chores"

    # Any member labels or assigns any task, from their own Domain. A task
    # travels whole and the later change wins (RFC 16.4), so Erin waits for
    # Bob's labels before she changes the same task.
    When Bob puts "Vacuum" in "Chores" in the categories "Red category" and "Weekly"
    Then within 30 seconds every member of "Chores" sees these tasks in it:
      | task      | categories           | assigned to |
      | Vacuum    | Red category, Weekly |             |
      | Groceries |                      |             |
      | Windows   |                      |             |

    When Erin assigns "Vacuum" in "Chores" to Bob
    And Alice assigns "Windows" in "Chores" to Erin
    Then within 30 seconds every member of "Chores" sees these tasks in it:
      | task      | categories           | assigned to |
      | Vacuum    | Red category, Weekly | Bob         |
      | Groceries |                      |             |
      | Windows   |                      | Erin        |

    # Carol is not on the list, so nobody can give her a task of it.
    When Bob tries to assign "Groceries" in "Chores" to Carol
    Then that is refused with 400 "invalid"

    # A change of the categories replaces them, and the assignee stays.
    When Ann puts "Vacuum" in "Chores" in the categories "Weekly"
    Then within 30 seconds every member of "Chores" sees these tasks in it:
      | task      | categories | assigned to |
      | Vacuum    | Weekly     | Bob         |
      | Groceries |            |             |
      | Windows   |            | Erin        |

    # Erin leaves: Windows is no longer hers for anyone who is still on it.
    When Erin leaves the list "Chores"
    Then within 30 seconds every member of "Chores" has it with the members Alice, Ann and Bob
    And within 30 seconds every member of "Chores" sees these tasks in it:
      | task      | categories | assigned to |
      | Vacuum    | Weekly     | Bob         |
      | Groceries |            |             |
      | Windows   |            |             |
    And Carol and Eddie have no task lists
    And no email has left any Domain containing:
      | Chores |
      | Weekly |
